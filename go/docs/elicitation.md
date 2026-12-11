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
must be a string, a number, a boolean, or a list of choices (see
[Titles, choices, and limits](#titles-choices-and-limits)); `Elicit` panics
for any other `T`.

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
`client.WithElicitationHandler`, and retries the call for you, so `CallTool`
returns the final result:

```go
func ExampleElicit_client() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy", deploy)

	ctx := context.Background()
	approve := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{
			"approve": true,
			"reason":  "hotfix",
		}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(approve))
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
	dismiss := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "cancel"}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(dismiss))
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
	decline := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "decline"}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(decline))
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

## Titles, choices, and limits

More struct tags shape a field. The tags are the ones a tool's arguments
use, listed in [Tools](tools.md#arguments-and-the-input-schema), and elicitation adds meaning
to three:

- `enum:"low,high"` on a string limits the answer to those values, and
  `enumtitles:"Low priority,High priority"` gives the user a name for each.
- `enum:"api,ui,docs"` on a `[]string` makes a multi-select list: the user
  picks any number of those values. `minitems` and `maxitems` limit how
  many.
- `format`, `minlength`, `maxlength`, `minimum`, and `maximum` limit what
  the user can type.

```go
type Ticket struct {
	Title    string   `json:"title" minlength:"3" maxlength:"80"`
	Contact  string   `json:"contact" format:"email"`
	Priority string   `json:"priority" enum:"low,high" enumtitles:"Low priority,High priority"`
	Areas    []string `json:"areas" enum:"api,ui,docs" minitems:"1"`
	Severity int      `json:"severity,omitempty" minimum:"1" maximum:"5"`
}
```

```go
func ExampleElicit_fieldTags() {
	s := fastmcp.New("support")
	fastmcp.AddTool(s, "file_ticket", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.Elicit[Ticket](ctx, "ticket", "Describe the problem")
		if err != nil {
			return "", err
		}
		t := answer.Value
		return fmt.Sprintf("%s (%s) from %s about %v", t.Title, t.Priority, t.Contact, t.Areas), nil
	})

	ctx := context.Background()
	fill := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{
			"title":    "Login fails",
			"contact":  "ada@example.com",
			"priority": "high",
			"areas":    []any{"api", "docs"},
		}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(fill))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "file_ticket", nil))
	_ = c.Close()
	// Output: Login fails (high) from ada@example.com about [api docs] <nil>
}
```

The server checks the answer against these limits, so a handler never
sees a value outside the set or outside a range. A form also has to be one
the protocol allows, so `Elicit` panics for a `format` other than `email`,
`uri`, `date`, or `date-time`, for a minimum above its maximum (or a
negative or inverted length or item count), and for an `enum` on a field
that is not a string.

## Asking for one value

A form with one field does not need a struct. `fastmcp.ElicitValue[V]`
asks for a single string, bool, int, int64, or float64, in a form with one
field named `value`. A `bool` makes a confirmation:

```go
func ExampleElicitValue() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "drop_table", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitValue[bool](ctx, "sure", "Drop the users table?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value {
			return "kept the table", nil
		}
		return "dropped the table", nil
	})

	ctx := context.Background()
	yes := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": true}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(yes))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "drop_table", nil))
	_ = c.Close()
	// Output: dropped the table <nil>
}
```

`fastmcp.ElicitChoice` and `fastmcp.ElicitChoices` ask the user to pick
from a list you build at run time. Each `fastmcp.Choice` has a `Value`,
which the handler gets back, and a `Title`, which the user sees; an empty
`Title` shows the `Value`. They return a `*fastmcp.Error` when the list is empty, has an
empty `Value`, or repeats a `Value`.

```go
var environments = []fastmcp.Choice{
	{Value: "dev", Title: "Development"},
	{Value: "stg", Title: "Staging"},
	{Value: "prd", Title: "Production"},
}
```

```go
func ExampleElicitChoice() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy_to", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitChoice(ctx, "env", "Where should it go?", environments...)
		if err != nil {
			return "", err
		}
		return "deploying to " + answer.Value, nil
	})

	ctx := context.Background()
	pick := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "stg"}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(pick))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy_to", nil))
	_ = c.Close()
	// Output: deploying to stg <nil>
}
```

`ElicitChoices` returns a `[]string` of the values picked, which can be
empty:

```go
func ExampleElicitChoices() {
	s := fastmcp.New("deployer")
	fastmcp.AddTool(s, "deploy_all", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitChoices(ctx, "envs", "Where should it go?", environments...)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("deploying to %v", answer.Value), nil
	})

	ctx := context.Background()
	pick := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": []any{"dev", "stg"}}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(pick))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "deploy_all", nil))
	_ = c.Close()
	// Output: deploying to [dev stg] <nil>
}
```

## Sending the user to a URL

Some answers should never pass through the client or the model: a sign-in
with a third party, a payment, an API key. `fastmcp.ElicitURL` asks the
client to send the user to a URL instead of showing a form. The user's
data goes to that page, and the handler learns only what the user chose to
do. The answer's `Action` is `"accept"` when the user agreed to open the
URL, which does not mean they finished what the page asks, `"decline"` when
they refused, and `"cancel"` when they dismissed the request. `Value` is
empty.

```go
func ExampleElicitURL() {
	s := fastmcp.New("calendar")
	fastmcp.AddTool(s, "connect_calendar", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitURL(ctx, "consent", "Connect your calendar to continue.", "https://calendar.example.com/consent")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() {
			return "calendar not connected", nil
		}
		return "waiting for the calendar", nil
	})

	ctx := context.Background()
	open := func(_ context.Context, _ string, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("open:", params.URL)
		return &mcp.ElicitResult{Action: "accept"}, nil
	}
	caps := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}}
	c, err := client.Connect(ctx, s.InMemory(), client.WithCapabilities(caps), client.WithElicitationHandler(open))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "connect_calendar", nil))
	_ = c.Close()
	// Output:
	// open: https://calendar.example.com/consent
	// waiting for the calendar <nil>
}
```

The client must have declared `elicitation.url`, or the call fails with
the missing-capability error. `ElicitURL` returns a `*fastmcp.Error` when the
URL is not an absolute `http` or `https` URL, or has a user name or password.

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
	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"merge": true}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(approve))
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
	answer := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		names := map[string]string{"First name?": "Ada", "Last name?": "Lovelace"}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": names[message]}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(answer))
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
arguments, for a different caller, or by a server with a different name, or
when the state is older than its time to live. The caller is the token's
client ID, issuer, and subject, as the Python SDK binds it, so state sealed
for one user does not work with another user's token, or with none. The client gets one error for all of these:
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
	answer := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"address": "ada@example.com"}}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(answer))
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

A request that is not an elicitation, such as a sampling request or a
roots request, goes out the same way. `fastmcp.InputResponse[R]` reads the
client's answer by ID in the round that has it, where `R` is the answer's
type: `*mcp.CreateMessageResult` for sampling, `*mcp.ListRootsResult` for
roots, or `*mcp.ElicitResult`. It reports false until the client has
answered, which is the moment to ask:

```go
func ExampleInputResponse() {
	s := fastmcp.New("summarizer")
	fastmcp.AddTool(s, "summarize", func(ctx context.Context, _ struct{}) (string, error) {
		answer, ok := fastmcp.InputResponse[*mcp.CreateMessageResult](ctx, "summary")
		if !ok {
			return "", fastmcp.NeedInput(mcp.InputRequestMap{"summary": &mcp.CreateMessageParams{
				Messages:  []*mcp.SamplingMessage{{Role: "user", Content: fastmcp.Text("Summarize the meeting.")}},
				MaxTokens: 100,
			}})
		}
		text, _ := answer.Content.(*mcp.TextContent)
		return "summary: " + text.Text, nil
	})

	ctx := context.Background()
	model := func(context.Context, []*mcp.SamplingMessage, *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
		return &mcp.CreateMessageResult{Model: "stub", Role: "assistant", Content: fastmcp.Text("shipped on Friday")}, nil
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithSamplingHandler(model))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "summarize", nil))
	_ = c.Close()
	// Output: summary: shipped on Friday <nil>
}
```

One round can ask for several requests of different kinds, and the retry
holds an answer for each. Answers from earlier rounds stay readable in later
ones. Sampling and roots are deprecated in 2026-07-28 and still work for
clients that declare them. go-sdk decodes every sampling answer as a result
that can hold several content blocks;
`InputResponse[*mcp.CreateMessageResult]` converts an answer with one block,
and reports false for an answer with more, which
`InputResponse[*mcp.CreateMessageWithToolsResult]` reads.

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
	approve := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}
	for _, opts := range [][]client.Option{nil, {client.WithElicitationHandler(approve)}} {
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
