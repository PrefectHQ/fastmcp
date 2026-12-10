---
title: Elicitation
description: Ask the user for input in the middle of a tool call, resource read, or prompt, and keep values between rounds.
---

Some operations should not finish without a person's say-so. A deploy to
production, a refund, or a bulk delete needs a confirmation, and a sign-up
may need an address the model does not have. Elicitation lets a handler
stop, ask the user a question through the client, and carry on with the
answer.

## How a call asks for input

MCP 2026-07-28 has no open connection that the server can push a question
down. A handler that needs input ends the current round instead: the server
answers the call with an input-required result that holds the questions
and a sealed `requestState`. The client asks the user, then calls again
with the same arguments, the answers, and the `requestState`. The server
runs the handler again from the top, and this time the answers are there.

That has one consequence for how you write handlers: **code before the
question runs once per round.** Keep it free of side effects, or store what
it computed with `fastmcp.SetState` so the next round can skip it. The
section [Keeping values between rounds](#keeping-values-between-rounds)
shows how.

Tools, resources, resource templates, and prompts can all ask for input.
The examples on this page use tools.

## Asking with Elicit

`fastmcp.Elicit[T]` asks the client to fill in a form whose fields are
those of the struct `T`. The form's schema comes from `T` the same way a
tool's input schema comes from its argument struct: the `json` tag names
each field, `omitempty` makes it optional, and the `jsonschema` tag
describes it. The protocol allows only flat forms, so every field of `T`
must be a string, a number, or a boolean; `Elicit` panics for any other
`T`.

```go
type DeployArgs struct {
	Service string `json:"service" jsonschema:"The service to deploy"`
}

type DeployApproval struct {
	Approve bool   `json:"approve" jsonschema:"Deploy now"`
	Reason  string `json:"reason,omitempty" jsonschema:"Why, for the audit log"`
}

func deploy(ctx context.Context, in DeployArgs) (string, error) {
	answer, err := fastmcp.Elicit[DeployApproval](ctx, "approval", "Deploy "+in.Service+" to production?")
	if err != nil {
		return "", err
	}
	if !answer.Accepted() || !answer.Value.Approve {
		return "did not deploy " + in.Service, nil
	}
	return fmt.Sprintf("deployed %s (%s)", in.Service, answer.Value.Reason), nil
}
```

The second argument is an ID that names the question within this call, so
two questions in one handler need two IDs. The third is the message the
user sees.

The first time the handler reaches `Elicit`, `Elicit` returns an error.
Return it as it is: it ends the round with the request for input. When the
client calls again with the answer, the handler runs from the top, and
`Elicit` returns the answer instead.

The FastMCP for Go client answers with the handler you give to
`client.WithElicitation`, and retries the call for you, so `CallTool`
returns the final result:

```go
func ExampleElicit_client() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	approve := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", req.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{
			"approve": true,
			"reason":  "hotfix",
		}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy", DeployArgs{Service: "checkout"}))
	_ = c.Close()
	// Output:
	// asked: Deploy checkout to production?
	// deployed checkout (hotfix) <nil>
}
```

## The answer

`Elicit` returns a `fastmcp.Elicited[T]`. Its `Action` is `"accept"` when
the user submitted the form, `"decline"` when they refused, and `"cancel"`
when they dismissed it without choosing. `Value` holds the submitted form
when the action is `"accept"`, and the zero value of `T` otherwise.

```go
func ExampleElicited() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "rollback", func(ctx context.Context, in DeployArgs) (string, error) {
		answer, err := fastmcp.Elicit[DeployApproval](ctx, "approval", "Roll back "+in.Service+"?")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("action %q, approve %v", answer.Action, answer.Value.Approve), nil
	})

	ctx := context.Background()
	dismiss := func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "cancel"}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(dismiss))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "rollback", DeployArgs{Service: "checkout"}))
	_ = c.Close()
	// Output: action "cancel", approve false <nil>
}
```

`Accepted` reports whether the user submitted the form. Check it before you
act on `Value`, because a declined form has a zero `Value`, which reads
the same as a form the user submitted with every field empty or false:

```go
func ExampleElicited_Accepted() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	decline := func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "decline"}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(decline))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy", DeployArgs{Service: "checkout"}))
	_ = c.Close()
	// Output: did not deploy checkout <nil>
}
```

When the client accepts with a form that does not match `T`'s schema,
`Elicit` returns a `*fastmcp.Error`, so the client sees what was wrong.
Fields with a `default` tag get their default when the form leaves them
out.

A client without an elicitation handler does not declare the elicitation
capability. The server does not send a request to a client that cannot
answer it, so the call fails with the protocol's missing-capability error,
code -32021, whose message names the capability:

```go
func ExampleElicit_noHandler() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	_, err = c.CallTool(ctx, "deploy", DeployArgs{Service: "checkout"})
	fmt.Println(err)
	_ = c.Close()
	// Output: calling "tools/call": fastmcp: the request needs the client's elicitation capability, which the client did not declare
}
```

## Keeping values between rounds

Because the handler runs from the top in every round, anything it computes
before a question is computed again. `fastmcp.SetState` stores a value for
the next round, and `fastmcp.State[T]` reads it back, decoded as `T`. This
handler scans for duplicates once, even though it runs twice:

```go
type MergeApproval struct {
	Merge bool `json:"merge" jsonschema:"Merge the duplicate contacts"`
}
```

```go
func ExampleSetState() {
	scans := 0
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "merge_duplicates", func(ctx context.Context, _ struct{}) (string, error) {
		found, ok := fastmcp.State[int](ctx, "duplicates")
		if !ok {
			scans++
			found = 4
			if err := fastmcp.SetState(ctx, "duplicates", found); err != nil {
				return "", err
			}
		}
		answer, err := fastmcp.Elicit[MergeApproval](ctx, "merge", fmt.Sprintf("Merge %d duplicates?", found))
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value.Merge {
			return "merged nothing", nil
		}
		return fmt.Sprintf("merged %d duplicates after %d scan", found, scans), nil
	})

	ctx := context.Background()
	approve := func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"merge": true}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(approve))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "merge_duplicates", nil))
	_ = c.Close()
	// Output: merged 4 duplicates after 1 scan <nil>
}
```

A value set in one round is there in every later round of the same call.
This handler asks two questions, so it runs three times, and it counts the
rounds in state:

```go
type ContactName struct {
	Name string `json:"name"`
}
```

```go
func ExampleState_rounds() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "add_contact", func(ctx context.Context, _ struct{}) (string, error) {
		rounds, _ := fastmcp.State[int](ctx, "rounds")
		if err := fastmcp.SetState(ctx, "rounds", rounds+1); err != nil {
			return "", err
		}
		first, err := fastmcp.Elicit[ContactName](ctx, "first", "First name?")
		if err != nil {
			return "", err
		}
		last, err := fastmcp.Elicit[ContactName](ctx, "last", "Last name?")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("added %s %s in round %d", first.Value.Name, last.Value.Name, rounds+1), nil
	})

	ctx := context.Background()
	answer := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		names := map[string]string{"First name?": "Ada", "Last name?": "Lovelace"}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": names[req.Params.Message]}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(answer))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "add_contact", nil))
	_ = c.Close()
	// Output: added Ada Lovelace in round 3 <nil>
}
```

State lasts only as long as the call. A value set in a round that ends any
other way, with a result or an error, is dropped. `SetState` returns an
error when the value does not marshal to JSON.

## Sealed request state

The answers so far and the values from `SetState` travel to the client in
`requestState`, and the client sends them back. The client is not trusted
with them: the server encrypts and authenticates the state with AES-256-GCM,
and binds it to the call it belongs to. A retry is refused when its state
was sealed for a different method, tool, resource, or prompt, for different
arguments, or by a server with a different name, or when the state is older
than its time to live. The client gets one error for all of these:
`Invalid or expired requestState`.

Two server options control sealing; [Running](running.md#request-state)
covers both:

- `fastmcp.WithStateKey` sets the secret. Every replica behind one URL
  needs the same secret, because a retry can reach any of them. Without
  it, the server reads `FASTMCP_REQUEST_STATE_KEY`, and without that it
  uses a random secret for the life of the process.
- `fastmcp.WithStateTTL` sets how long state stays valid. The default is
  10 minutes.

## Asking with a schema you write

`Elicit` builds the form from a Go struct. When you need a schema that a
struct cannot express, such as a string with `"format": "email"`, build the
request yourself and return `fastmcp.NeedInput`. It takes a map from
question ID to the SDK's `*mcp.ElicitParams`, and ends the round the same
way `Elicit` does. In the next round, `Elicit` with the same ID returns the
answer, decoded into your struct:

```go
type Subscription struct {
	Address string `json:"address"`
}
```

```go
func ExampleNeedInput() {
	s := fastmcp.New("newsletter")
	fastmcp.AddTool(s, "subscribe", func(ctx context.Context, _ struct{}) (string, error) {
		if asked, _ := fastmcp.State[bool](ctx, "asked"); !asked {
			if err := fastmcp.SetState(ctx, "asked", true); err != nil {
				return "", err
			}
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"email": &mcp.ElicitParams{
				Mode:    "form",
				Message: "Where should the newsletter go?",
				RequestedSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{"address": map[string]any{"type": "string", "format": "email"}},
					"required":   []string{"address"},
				},
			}})
		}
		answer, err := fastmcp.Elicit[Subscription](ctx, "email", "")
		if err != nil {
			return "", err
		}
		return "subscribed " + answer.Value.Address, nil
	})

	ctx := context.Background()
	answer := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", req.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"address": "ada@example.com"}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(answer))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "subscribe", nil))
	_ = c.Close()
	// Output:
	// asked: Where should the newsletter go?
	// subscribed ada@example.com <nil>
}
```

A tool that builds its whole result itself can instead return a
`*fastmcp.ToolResult` with `InputRequests` set; the server seals the round
state in the same way.

`NeedInput` with an empty map is a programming error: the call fails with
an internal JSON-RPC error instead of asking the client for nothing.

## Clients that cannot answer

The protocol forbids a server to send a client a request it did not
declare a capability for. Elicitation needs the `elicitation` capability,
sampling the `sampling` capability, and a roots request the `roots`
capability. When a round asks for one the client did not declare, the call
fails with the missing-capability error, code -32021, which an HTTP client
receives with status 400 Bad Request.

Elicitation has two modes, and the capability names which the client
supports. An `elicitation` object with a `form` key declares form mode, one
with a `url` key declares URL mode, and an empty object declares form mode
only, as the protocol specifies. A `NeedInput` request that is an
`*mcp.ElicitParams` with `Mode` set to `"url"` needs `elicitation.url`, and
one in form mode, which `Elicit` always sends, needs `elicitation.form` or
an empty object. A client that declared only the other mode gets the
missing-capability error too, and the error's `data.requiredCapabilities`
names the mode that was missing, for example `{"elicitation": {"url": {}}}`.

`fastmcp.ClientCapabilities` returns what the client declared with the
request, so a handler can ask only clients that can answer. This tool asks
for approval when it can, and takes the safe path when it cannot:

```go
func ExampleClientCapabilities() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", func(ctx context.Context, _ struct{}) (string, error) {
		// Ask for approval only from a client that can answer; deploy to
		// staging otherwise.
		if fastmcp.ClientCapabilities(ctx).Elicitation == nil {
			return "deployed to staging", nil
		}
		approval, err := fastmcp.Elicit[DeployApproval](ctx, "approval", "Deploy to production?")
		if err != nil {
			return "", err
		}
		if !approval.Value.Approve {
			return "deployed to staging", nil
		}
		return "deployed to production", nil
	})

	ctx := context.Background()
	approve := func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}
	for _, opts := range [][]client.Option{nil, {client.WithElicitation(approve)}} {
		c, err := client.Connect(ctx, s.InMemory(), opts...)
		if err != nil {
			panic(err)
		}
		fmt.Println(client.CallToolAs[string](ctx, c, "deploy", nil))
		_ = c.Close()
	}
	// Output:
	// deployed to staging <nil>
	// deployed to production <nil>
}
```
