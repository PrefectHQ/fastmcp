---
title: Prompts
description: Offer reusable message templates that users pick and fill in.
---

A prompt is a message template that the server offers and the user picks,
often as a slash command in the client. The user fills in the prompt's
arguments, and the server returns the messages that start the conversation.
Use a prompt for a task a user starts the same way each time, such as a
review or a summary. A [tool](tools.md) is for an operation the model
decides to call.

## Registering a prompt

`fastmcp.AddPrompt` registers a function that takes an argument struct and
returns the messages. A `string` result is one user message.

```go
type ReviewArgs struct {
	Topic string `json:"topic" jsonschema:"What to review"`
	Depth int    `json:"depth,omitempty" jsonschema:"How many passes to make, 1 to 3" default:"1"`
}
```

```go
func reviewNotes(_ context.Context, a ReviewArgs) (string, error) {
	return "Review the notes about " + a.Topic + " in " + strconv.Itoa(a.Depth) + " passes.", nil
}
```

```go
func ExampleAddPrompt() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", reviewNotes, fastmcp.Description("Start a review of some notes."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.GetPrompt(ctx, "review", map[string]string{"topic": "errors", "depth": "2"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Description)
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	fmt.Println(res.Messages[0].Role, text.Text)
	_ = c.Close()
	// Output:
	// Start a review of some notes.
	// user Review the notes about errors in 2 passes.
}
```

The description from `fastmcp.Description` is listed with the prompt. When
the function returns a `string` or messages, the server also copies it
into the result.

A prompt registered under a name that is already registered replaces the
earlier one, and the server logs a warning.

## Arguments

The prompt's arguments are the fields of the argument struct, named by
their `json` tags, with the `jsonschema` tag as each one's description. An
argument is required unless its `json` tag has `omitempty` or `omitzero`,
or it has a `default` tag.

Clients send every prompt argument as a string. A `string` field takes the
value as it is, and any other field decodes it as JSON, so `"2"` is the
number 2 in an `int` field. A value that does not decode is an
invalid-params error that names the argument and the JSON it needs, such
as `invalid arguments: "depth" must be an integer, not "deep"`; for a sized
integer such as `int8` it gives the range too. A field that implements
`encoding.TextUnmarshaler`, such as a `time.Time`, reports its own error
after the argument's name.

```go
func ExampleAddPrompt_arguments() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", reviewNotes)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, arg := range prompts[0].Arguments {
		fmt.Printf("%s required=%v: %s\n", arg.Name, arg.Required, arg.Description)
	}
	_, err = c.GetPrompt(ctx, "review", map[string]string{"topic": "errors", "depth": "deep"})
	fmt.Println(err)
	_ = c.Close()
	// Output:
	// topic required=true: What to review
	// depth required=false: How many passes to make, 1 to 3
	// calling "prompts/get": invalid arguments: "depth" must be an integer, not "deep"
}
```

Prompt arguments are not validated against a schema the way tool arguments
are: an `enum` tag has no effect, and arguments the struct does not have
are ignored.

## Return values

| Result type | What the client receives |
| --- | --- |
| `string` | One message with the role `user`. |
| `[]*mcp.PromptMessage` | Those messages. |
| `*fastmcp.PromptResult` | The result as the function built it. |

Return messages to start the conversation with more than one turn:

```go
func ExampleAddPrompt_messages() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "rewrite", func(_ context.Context, a ReviewArgs) ([]*mcp.PromptMessage, error) {
		return []*mcp.PromptMessage{
			{Role: "user", Content: fastmcp.Text("Rewrite my notes about " + a.Topic + ".")},
			{Role: "assistant", Content: fastmcp.Text("Which notes should I start with?")},
		}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.GetPrompt(ctx, "rewrite", map[string]string{"topic": "Go"})
	if err != nil {
		log.Fatal(err)
	}
	for _, m := range res.Messages {
		text, _ := m.Content.(*mcp.TextContent)
		fmt.Println(m.Role+":", text.Text)
	}
	_ = c.Close()
	// Output:
	// user: Rewrite my notes about Go.
	// assistant: Which notes should I start with?
}
```

Return a `*fastmcp.PromptResult` to set every field yourself, such as a
description that depends on the arguments. It must not set `RequestState`;
use `fastmcp.SetState` to keep values between rounds, as
[Elicitation](elicitation.md) describes.

```go
func ExamplePromptResult() {
	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", func(_ context.Context, a ReviewArgs) (*fastmcp.PromptResult, error) {
		return &fastmcp.PromptResult{
			Description: "A review of " + a.Topic,
			Messages: []*mcp.PromptMessage{
				{Role: "user", Content: fastmcp.Text("Review my notes about " + a.Topic + ".")},
			},
		}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.GetPrompt(ctx, "review", map[string]string{"topic": "testing"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Description)
	text, _ := res.Messages[0].Content.(*mcp.TextContent)
	fmt.Println(text.Text)
	_ = c.Close()
	// Output:
	// A review of testing
	// Review my notes about testing.
}
```

## Completion

A client can ask the server to complete a prompt argument while the user
types. `fastmcp.Complete` names an argument of the prompt's argument struct
and gives a function that returns the candidates for what the user has
typed so far. Filter by the value, so that the list narrows as the user
types:

```go
type poemArgs struct {
	Theme string `json:"theme"`
}

func writePoem(_ context.Context, a poemArgs) (string, error) { return "A poem about " + a.Theme, nil }

var themes = []string{"nature", "night", "love", "adventure"}

// themesStartingWith lists the themes that begin with value.
func themesStartingWith(_ context.Context, value string, _ map[string]string) ([]string, error) {
	var out []string
	for _, theme := range themes {
		if strings.HasPrefix(theme, value) {
			out = append(out, theme)
		}
	}
	return out, nil
}
```

```go
func ExampleComplete() {
	s := fastmcp.New("poems")
	fastmcp.AddPrompt(s, "write_poem", writePoem, fastmcp.Complete("theme", themesStartingWith))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "write_poem"}
	res, err := c.Complete(context.Background(), ref, "theme", "n", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Completion.Values)
	_ = c.Close()
	// Output: [nature night]
}
```

The function also receives the values of the other arguments that the user
has already chosen, which is nil when there are none.

A server that answers completion for many prompts in one place sets a
server-wide handler with `fastmcp.WithCompletion`, as Python FastMCP's
`@mcp.completion` does. The handler receives a `CompletionRequest` with the
reference (a prompt, by name, or a resource template, by its URI), the
argument name and value, and the resolved arguments, and returns a
`Completion`, or nil for no candidates. It answers every request that no
`Complete` option answers:

```go
func ExampleWithCompletion() {
	s := fastmcp.New("poems", fastmcp.WithCompletion(func(_ context.Context, req *fastmcp.CompletionRequest) (*fastmcp.Completion, error) {
		if req.Ref.Name == "write_poem" && req.Argument == "theme" {
			values, _ := themesStartingWith(context.Background(), req.Value, nil)
			return &fastmcp.Completion{Values: values}, nil
		}
		return nil, nil
	}))
	fastmcp.AddPrompt(s, "write_poem", writePoem)

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "write_poem"}
	res, err := c.Complete(context.Background(), ref, "theme", "a", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Completion.Values)
	_ = c.Close()
	// Output: [adventure]
}
```

A response holds at most 100 values. When a function returns more, the
server sends the first 100, sets `total` to the number returned, and sets
`hasMore`. A handler that fetched only part of a larger set returns a
`Completion` with its own `Total` and `HasMore`.

A server advertises the `completions` capability only when it has a handler
or a `Complete` option, which is why `Complete` panics when it would add
the capability after the server has started serving. A request that names a prompt
or template the server does not serve is refused with a -32602 error, as
the specification advises, before any handler runs, so a handler cannot be
used to probe for components. Python FastMCP answers such a request with an
empty list. A panic in a function or handler is sent to the client as an
error and logged, as a panic in a tool is. Completion runs inside the
server's middleware chain, and it is not filtered by a prompt's
visibility, so a function that computes candidates a caller should not see
checks the caller itself.

## Options

`fastmcp.Description`, `fastmcp.Title`, `fastmcp.Tags`, and `fastmcp.Meta`
set what clients list for a prompt. A slice of `fastmcp.PromptOption` holds
them.

```go
func ExamplePromptOption() {
	reviewing := []fastmcp.PromptOption{fastmcp.Title("Review"), fastmcp.Tags("review")}

	s := fastmcp.New("notes")
	fastmcp.AddPrompt(s, "review", reviewNotes,
		append(reviewing, fastmcp.Description("Start a review of some notes."))...)

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(prompts[0].Title, prompts[0].Description, prompts[0].Meta)
	_ = c.Close()
	// Output: Review Start a review of some notes. map[fastmcp:map[tags:[review]]]
}
```

## Errors

An error from the function is a JSON-RPC error with the error's message.
`fastmcp.WithMaskErrorDetails` hides that message unless the error wraps a
`*fastmcp.Error`, as for [tools](tools.md#errors); the client then sees
`Error rendering prompt '<name>'`. A function that panics gives a JSON-RPC
internal error, masked the same way, and the server logs the panic and its
stack trace.

`fastmcp.AddPrompt` panics when the program starts if the argument type is
not a struct, if a `default` tag does not decode into its field, or if the
result type is not one of the three in the table above.
