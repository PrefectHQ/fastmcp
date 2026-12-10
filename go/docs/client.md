---
title: Client
description: Connect to an MCP server from Go, call its tools, read its resources, and render its prompts.
---

The `client` package connects to any MCP server that speaks protocol version
2026-07-28: a FastMCP server in the same process, a program that serves
stdio, or a server at a URL. Use it to test your own server through the same
calls a real client makes, to call another server from a Go program, or to
script against one.

The client is a thin layer over the official Go SDK. Results and handler
arguments are the SDK's `mcp` types, such as `*mcp.CallToolResult` and
`*mcp.ElicitRequest`, so the `mcp` package is part of this package's API. The
examples on this page name the client `c`.

## Connect

`client.Connect` takes a context, a target, and options, and returns a
`*client.Client`. The context bounds connecting only; the connection lasts
until you call `c.Close`. The target is an `mcp.Transport`, and there are
three ways to get one:

| Target | Where the server runs |
| --- | --- |
| `s.InMemory()` | A `*fastmcp.Server` in the same process. |
| `client.HTTP(url)` | A Streamable HTTP endpoint, such as `http://127.0.0.1:8000/mcp`. |
| `client.Command(name, args...)` | A program that the client starts and speaks to over its standard input and output. |

In memory is the quickest way to reach a server you built in the same
program, and it is what tests use (see [Testing](testing.md)):

```go
func ExampleClient() {
	s := fastmcp.New("notes", fastmcp.WithVersion("1.2.0"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name, c.ServerInfo().Version, c.ProtocolVersion())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes 1.2.0 2026-07-28
}
```

### Over HTTP

`client.HTTP` returns a transport for a Streamable HTTP endpoint. Here the
server is mounted at `/mcp` of a test HTTP server, as a program would mount
it in its own mux (see [Running](running.md)):

```go
func ExampleHTTP() {
	s := fastmcp.New("notes")
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler())
	web := httptest.NewServer(mux)

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL+"/mcp"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}
```

`client.WithHTTPClient` sets the `*http.Client` that sends the requests,
which is where custom headers, TLS settings, and timeouts go. Any other field
of the SDK's `mcp.StreamableClientTransport` can be set with your own
`client.HTTPOption`, which is a function that receives the transport.

### A program over stdio

`client.Command` starts a program and speaks to it over its standard input
and output. Any FastMCP server whose `main` calls `Run` serves stdio by
default. The program's standard error goes to your program's standard
error, so a server that fails on start can say why. The program inherits
your program's environment and working directory; `client.Command` has no
way to set either yet. Closing the client stops the program.

```go
// This example is compiled but not run, because it starts another program.
// The program is a server that calls Run, which serves stdio.
func ExampleCommand() {
	ctx := context.Background()
	c, err := client.Connect(ctx, client.Command("go", "run", "./examples/unit-converter"))
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(tools), "tools")
	// Closing the client stops the program.
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
}
```

### The protocol version

The client speaks only protocol version 2026-07-28. When a server answers
with an older version, `Connect` closes the connection and returns an error
that wraps `client.ErrUnsupportedProtocol`:

```go
func ExampleErrUnsupportedProtocol() {
	// An SDK server that speaks only the protocol version before 2026-07-28.
	old := mcp.NewServer(&mcp.Implementation{Name: "old", Version: "1"},
		&mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	serverEnd, clientEnd := mcp.NewInMemoryTransports()

	ctx := context.Background()
	ss, err := old.Connect(ctx, serverEnd, nil)
	if err != nil {
		log.Fatal(err)
	}

	_, err = client.Connect(ctx, clientEnd)
	fmt.Println(errors.Is(err, client.ErrUnsupportedProtocol))
	fmt.Println(err)
	if err := ss.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// true
	// unsupported MCP protocol version: the server negotiated 2025-11-25, and this client speaks only 2026-07-28
}
```

[Protocol](protocol.md) explains what that means for servers and clients
built on older versions.

## Call tools

A tool call takes the tool's name and its arguments. The arguments can be
any value that marshals to a JSON object, such as the tool's own argument
struct or a `map[string]any`; `nil` sends no arguments. These examples call
a server with one tool:

```go
type DivideArgs struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

type Quotient struct {
	Value float64 `json:"value"`
}
```

```go
// newCalculator returns a server with one tool, divide, that fails when
// asked to divide by zero.
func newCalculator() *fastmcp.Server {
	s := fastmcp.New("calculator")
	fastmcp.AddTool(s, "divide", func(_ context.Context, in DivideArgs) (Quotient, error) {
		if in.B == 0 {
			return Quotient{}, fastmcp.Errorf("cannot divide %g by zero", in.A)
		}
		return Quotient{Value: in.A / in.B}, nil
	})
	return s
}
```

`client.CallToolAs[T]` decodes the result's `structuredContent` into a `T`.
For a tool that returns plain text, use `string`: when the result has no
structured content, `CallToolAs[string]` returns the text of the first
content block.

```go
func ExampleCallToolAs() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	q, err := client.CallToolAs[Quotient](ctx, c, "divide", DivideArgs{A: 7, B: 2})
	fmt.Println(q.Value, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 3.5 <nil>
}
```

`c.CallTool` returns the whole `*mcp.CallToolResult`, with its content blocks
and structured content.

When a tool fails, its result has `isError` set. `CallTool` and `CallToolAs`
turn that result into a `*client.ToolCallError`, whose `Message` is the text of
every text block, one per line, and whose `Result` is the whole result. `Tool`
is the tool's name. When the result has no text block, `Message` says that the
tool returned an error:

```go
func ExampleToolCallError() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallTool(ctx, "divide", DivideArgs{A: 7, B: 0})
	var toolErr *client.ToolCallError
	if errors.As(err, &toolErr) {
		fmt.Println(toolErr.Tool, "failed:", toolErr.Message)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: divide failed: cannot divide 7 by zero
}
```

`c.CallToolRaw` skips that check, and returns a failed result with a nil
error, for code that inspects failures itself:

```go
func ExampleClient_CallToolRaw() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.CallToolRaw(ctx, "divide", DivideArgs{A: 7, B: 0})
	fmt.Println(res.IsError, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true <nil>
}
```

Arguments that do not match the tool's input schema also come back as a
`*client.ToolCallError`, whose message is the validator's. Any other error means
the call itself failed: the connection broke, or no tool has that name.

## List, read, and render

`c.ListTools`, `c.ListResources`, `c.ListResourceTemplates`, and
`c.ListPrompts` return every item the server lists, following the pages of a
paginated list for you. `c.ReadResource` reads one resource by URI, which can
be a fixed resource or a URI that matches a template. `c.GetPrompt` renders a
prompt; its arguments are strings, as the protocol requires.

These examples use a server with one of each:

```go
type NoteParams struct {
	ID string `json:"id"`
}

type SummaryArgs struct {
	Topic string `json:"topic" jsonschema:"What the summary is about"`
}
```

```go
// newNotes returns a server with one of each component a client lists.
func newNotes() *fastmcp.Server {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "search", func(context.Context, struct{}) (string, error) {
		return "no notes yet", nil
	}, fastmcp.Description("Search notes by text."))
	fastmcp.AddResource(s, "config://theme", func(context.Context) (string, error) {
		return "dark", nil
	})
	fastmcp.AddResourceTemplate(s, "note://{id}", func(_ context.Context, p NoteParams) (string, error) {
		return "Note " + p.ID, nil
	})
	fastmcp.AddPrompt(s, "summarize", func(_ context.Context, a SummaryArgs) (string, error) {
		return "Summarize the notes about " + a.Topic + ".", nil
	})
	return s
}
```

```go
func ExampleClient_ListPrompts() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	prompts, err := c.ListPrompts(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, p := range prompts {
		for _, arg := range p.Arguments {
			fmt.Printf("%s(%s): %s, required %v\n", p.Name, arg.Name, arg.Description, arg.Required)
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: summarize(topic): What the summary is about, required true
}
```

```go
func ExampleClient_ReadResource() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.ReadResource(ctx, "note://42")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Contents[0].Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: Note 42
}
```

```go
func ExampleClient_GetPrompt() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newNotes().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	res, err := c.GetPrompt(ctx, "summarize", map[string]string{"topic": "Go"})
	if err != nil {
		log.Fatal(err)
	}
	msg := res.Messages[0]
	if text, ok := msg.Content.(*mcp.TextContent); ok {
		fmt.Println(msg.Role, text.Text)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: user Summarize the notes about Go.
}
```

## Answer the server

A server can ask the client for input in the middle of a call, and send log
messages and progress while it works. The client handles each one with a
function you pass as an option to `Connect`.

### Elicitation

When a tool, prompt, or resource read asks for input (see
[Elicitation](elicitation.md)), the client calls the `client.WithElicitation`
handler once for each question, sends the answers back, and retries the call.
The method you called returns the final result, so the retry is invisible to
your code. The client advertises the elicitation capability only when you
give this option; without it, the server does not ask, and the call fails
with the missing-capability error, code -32021.

Every client also declares the `io.modelcontextprotocol/skills` extension.
An option of your own that sets `Capabilities` in `mcp.ClientOptions` adds
to these declarations instead of being replaced by them.

```go
type DeleteArgs struct {
	ID string `json:"id"`
}

type Confirm struct {
	Yes bool `json:"yes" jsonschema:"Delete the note"`
}
```

```go
func ExampleWithElicitation() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "delete_note", func(ctx context.Context, in DeleteArgs) (string, error) {
		answer, err := fastmcp.Elicit[Confirm](ctx, "confirm", "Delete note "+in.ID+"?")
		if err != nil {
			return "", err
		}
		if !answer.Accepted() || !answer.Value.Yes {
			return "kept " + in.ID, nil
		}
		return "deleted " + in.ID, nil
	})

	// The handler answers every question the server asks. A real client
	// shows req.Params.Message to the user and returns their answer.
	confirm := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", req.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitation(confirm))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "delete_note", DeleteArgs{ID: "7"})
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// asked: Delete note 7?
	// deleted 7 <nil>
}
```

A real handler shows `req.Params.Message` and the requested form to a user,
and returns `"accept"` with the form's values, `"decline"`, or `"cancel"`.

### Logs and progress

In protocol version 2026-07-28, a server sends log messages for a request
only when the request asks for them, and progress only when the request
carries a progress token. `client.WithLogging` makes the client ask for
messages at every level on each request, and `client.WithProgress` makes it
send a token with every tool call, prompt, and resource read.

Notifications arrive on their own goroutine, so they can reach the handler
after the call that caused them returns. These examples pass them through a
channel to wait for them:

```go
// newImporter returns a server whose import tool logs and reports progress
// once per file.
func newImporter() *fastmcp.Server {
	s := fastmcp.New("importer")
	fastmcp.AddTool(s, "import", func(ctx context.Context, in ImportArgs) (string, error) {
		for i := range in.Files {
			fastmcp.Logger(ctx).Info("imported", "file", i+1)
			fastmcp.Progress(ctx, float64(i+1), float64(in.Files), "")
		}
		return "done", nil
	})
	return s
}
```

```go
func ExampleWithLogging() {
	// Log messages arrive on another goroutine, so the handler passes
	// them to the example through a channel.
	logs := make(chan *mcp.LoggingMessageRequest, 2)
	onLog := func(_ context.Context, req *mcp.LoggingMessageRequest) {
		logs <- req
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newImporter().InMemory(), client.WithLogging(onLog))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "import", ImportArgs{Files: 2}); err != nil {
		log.Fatal(err)
	}
	for range 2 {
		msg := (<-logs).Params
		// Data holds the record's message and attributes, and its time.
		if data, ok := msg.Data.(map[string]any); ok {
			fmt.Println(msg.Level, data["msg"], data["file"])
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// info imported 1
	// info imported 2
}
```

```go
func ExampleWithProgress() {
	// Progress notifications arrive on another goroutine, so the handler
	// passes them to the example through a channel.
	progress := make(chan *mcp.ProgressNotificationClientRequest, 2)
	onProgress := func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
		progress <- req
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newImporter().InMemory(), client.WithProgress(onProgress))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "import", ImportArgs{Files: 2}); err != nil {
		log.Fatal(err)
	}
	for range 2 {
		p := (<-progress).Params
		fmt.Printf("%g of %g\n", p.Progress, p.Total)
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 1 of 2
	// 2 of 2
}
```

In tests, `fastmcptest.Recorder` collects both kinds and waits for them (see
[Testing](testing.md)).

## Skills

`c.ListSkills`, `c.GetSkill`, and `c.ReadSkill` read the skills a server
serves under the `io.modelcontextprotocol/skills` extension. They return
`client.ErrNoSkillsExtension` when the server does not advertise it.
[Skills](skills.md) covers them.

## Reach the SDK

`c.Session` returns the SDK's `*mcp.ClientSession`, for any request this
package does not wrap. A `client.Option` is a function that receives the
SDK's `*mcp.ClientOptions`, so you can write your own to set a field this
package has no option for:

```go
func ExampleOption() {
	// An Option can set any field of the SDK's client options.
	withSDKLogger := client.Option(func(o *mcp.ClientOptions) {
		o.Logger = slog.New(slog.DiscardHandler)
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory(), withSDKLogger)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes
}
```
