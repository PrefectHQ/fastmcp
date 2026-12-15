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
`*mcp.ElicitParams`, so the `mcp` package is part of this package's API. The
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
which is where TLS settings and timeouts go. `client.WithTransport` changes
any other field of the SDK's `mcp.StreamableClientTransport`, such as
`MaxRetries` or `DisableStandaloneSSE`.

#### Headers and authentication

`client.WithHeader` sends a header with every request, and
`client.WithBearerToken` sends `Authorization: Bearer <token>`. They add to
the requests of the `*http.Client` you give, in either order, and leave that
client unchanged. They are sent only to the origin of the URL you pass to
`client.HTTP`, so a redirect to another origin does not carry a token.
`Connect` returns an error that wraps `client.ErrReservedHeader` when
`WithHeader` names `Accept`, `Content-Type`, `Last-Event-ID`, or any `Mcp-`
header. The SDK sets `Last-Event-ID` when it resumes an event stream.
In these examples, a gateway in front of the server answers 401 to a
request without the token.

```go
// newGateway serves s at its root, and answers 401 to a request whose
// Authorization header is not want.
func newGateway(s *fastmcp.Server, want string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.Handler().ServeHTTP(w, r)
	}))
}
```

```go
func ExampleWithBearerToken() {
	web := newGateway(fastmcp.New("notes"), "Bearer s3cret")

	ctx := context.Background()
	_, err := client.Connect(ctx, client.HTTP(web.URL))
	fmt.Println("without a token:", err != nil)

	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithBearerToken("s3cret")))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("with a token:", c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output:
	// without a token: true
	// with a token: notes
}
```

For a server that runs an OAuth flow, `client.WithOAuth` passes an
`auth.OAuthHandler` from the SDK's `auth` package to the transport. The SDK
asks the handler for a token on each request, and calls its `Authorize`
method when the server answers 401 or 403. This package does not open a
browser or run a flow itself; the handler you pass does. Do not combine it
with `WithBearerToken`, since both set the `Authorization` header.

```go
// tokenHandler is an OAuth handler with a token it already holds. A real
// one, such as the SDK's auth.AuthorizationCodeHandler, runs the OAuth flow
// when the server answers 401.
type tokenHandler struct{ token string }
```

```go
func (h tokenHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: h.token, TokenType: "Bearer"}), nil
}
```

```go
func (h tokenHandler) Authorize(context.Context, *http.Request, *http.Response) error {
	return fmt.Errorf("the token %q was refused", h.token)
}
```

```go
func ExampleWithOAuth() {
	web := newGateway(fastmcp.New("notes"), "Bearer from-oauth")

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithOAuth(tokenHandler{token: "from-oauth"})))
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

```go
func ExampleErrReservedHeader() {
	// The client sets Mcp-Session-Id itself.
	_, err := client.Connect(context.Background(), client.HTTP("http://127.0.0.1:1/mcp",
		client.WithHeader("Mcp-Session-Id", "mine")))
	fmt.Println(errors.Is(err, client.ErrReservedHeader))
	// Output: true
}
```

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
When `_meta.fastmcp.wrap_result` is true, it decodes the value under
`structuredContent.result`. For a tool that returns plain text without
structured content, `CallToolAs[string]` returns the first text block.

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

### Background tasks

A server with the `io.modelcontextprotocol/tasks` extension, such as a
Python FastMCP server with `fastmcp-tasks` or a Go server with the
[tasks package](tasks.md), can run a tool call as a
background task: it answers the call with a task, and the client asks for
the task's state with `tasks/get` until it ends. `c.CallTool` follows a
task to its result, as Python FastMCP's `call_tool` does, so a caller sees
no difference. The client polls every 20ms at first, doubling up to the
server's `pollIntervalMs`, or to 500ms when the server gives none. When the
task needs input, the client answers with the elicitation handler and sends
the answers with `tasks/update`. A task that failed or was cancelled comes
back as a `*client.ToolCallError`.

The client declares the tasks extension on every transport it can read raw
messages from: those of `client.HTTP`, `client.Command`, a server's
`InMemory`, and go-sdk's stdio, pipe, Streamable HTTP, and in-memory
transports. go-sdk drops the fields of a result it does not know, so the
client reads the task from the server's message itself. These examples use
a server with a small tasks extension, defined in the package's tests:

```go
// newBuildServer returns a server with the tasks extension of
// tasks_test.go, which runs "greet", "fail", and "forever" as background
// tasks and "now" at once. A greet task asks for a name.
func newBuildServer() *fastmcp.Server {
	s := fastmcp.New("builds", fastmcp.WithExtension(newTaskRunner()),
		fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))))
	for _, name := range []string{"greet", "fail", "forever", "now"} {
		addTool(s, name, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran " + name}}}, nil
		})
	}
	if err := s.Start(context.Background()); err != nil {
		log.Fatal(err)
	}
	return s
}
```

```go
// greetAda answers a request for a name with "Ada".
func greetAda(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}, nil
}
```

```go
func ExampleClient_CallTool_task() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory(), client.WithElicitationHandler(greetAda))
	if err != nil {
		log.Fatal(err)
	}

	// CallTool follows a task to its result, as Python FastMCP's call_tool
	// does.
	res, err := c.CallTool(ctx, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: hello Ada
}
```

`c.CallToolTask` returns as soon as the server has started the task, as
Python FastMCP's `call_tool_task` does. The `*client.ToolTask` it returns
has `ID`, `Status` (one `tasks/get`), `Wait` (poll until a given status, or
until the task ends), `Result` (follow the task to its result, answering
its input requests), and `Cancel` (`tasks/cancel`). A call the server runs
at once returns an error that wraps `client.ErrNotATask`, and a transport
of your own returns `client.ErrRawUnsupported`.

```go
func ExampleClient_CallToolTask() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory(), client.WithElicitationHandler(greetAda))
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "greet", nil)
	if err != nil {
		log.Fatal(err)
	}
	res, err := task.Result(ctx)
	if err != nil {
		log.Fatal(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(task.ID(), text.Text)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: task-1 hello Ada
}
```

```go
func ExampleToolTask_Cancel() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newBuildServer().InMemory())
	if err != nil {
		log.Fatal(err)
	}

	task, err := c.CallToolTask(ctx, "forever", nil)
	if err != nil {
		log.Fatal(err)
	}
	if err = task.Cancel(ctx); err != nil {
		log.Fatal(err)
	}
	ended, err := task.Wait(ctx, "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ended.Status)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: cancelled
}
```

`Wait` does not answer input requests, so `task.Wait(ctx, "input_required")`
returns a `*client.Task` whose `InputRequests` you can inspect before
`Result` answers them. A task that ends before it reaches the status you
asked for is returned as it ended, so check its `Status`. `Wait` gives up
after 300 seconds, as Python FastMCP's `ToolTask.wait` does by default,
with an error that wraps `client.ErrTimeout`.

### Time limits

`client.WithTimeout` bounds how long the client waits for the server, as
Python FastMCP's `timeout` does:

- Each response gets the limit. When a call asks for input, the limit
  applies to each round of the call, not to the time the handlers take to
  answer, so a slow user does not run the call out of time.
- When the server runs a tool call as a background task, `c.CallTool`
  gets the limit again for the whole task after the `tools/call` response:
  its polls, the waits between them, and its input requests, elicitation
  handler included. `CallTool` returns at the limit even when the handler
  ignores its context.

A request or task past the limit is cancelled, and fails with an error
that wraps `client.ErrTimeout`. Streams that stay open on purpose, the
list-changed stream and event subscriptions, have no limit, and neither
does `ToolTask.Result`. `ToolTask.Wait` has its own limit.

On a custom transport that hides the raw messages, the timer pauses
while the local input handlers run and starts a fresh interval when the
last one finishes. A retry with only `requestState` calls no handler, so
it shares the preceding round's limit on these transports.

```go
func ExampleWithTimeout() {
	ctx := context.Background()
	// patientServer's "hang" tool never answers.
	c, err := client.Connect(ctx, patientServer().InMemory(), client.WithTimeout(50*time.Millisecond))
	if err != nil {
		log.Fatal(err)
	}

	_, err = c.CallTool(ctx, "hang", nil)
	fmt.Println(err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: client: tools/call: no answer within 50ms: the server did not answer within the client's timeout
}
```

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
[Elicitation](elicitation.md)), the client calls the
`client.WithElicitationHandler` handler once for each question, sends the answers back, and retries the call.
The method you called returns the final result, so the retry is invisible to
your code. The client advertises the elicitation capability only when you
give this option; without it, the server does not ask, and the call fails
with the missing-capability error, code -32021.

Every client also declares the `io.modelcontextprotocol/skills` extension.
`client.WithCapabilities` declares capabilities that no handler option
implies, such as experimental ones. A handler option declares its capability
only when the value leaves it unset, so a value you pass wins; the one
addition inside a value is the `tools` of sampling, which
`WithSamplingToolsHandler` fills in. The value you pass is not changed.

The client calls the elicitation, sampling, and roots handlers from several
goroutines at once when a server sends several input requests together, or
when calls run in parallel. A handler that prompts a single user must
serialize itself.

```go
type DeleteArgs struct {
	ID string `json:"id"`
}

type Confirm struct {
	Yes bool `json:"yes" jsonschema:"Delete the note"`
}
```

```go
func ExampleWithElicitationHandler() {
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
	// shows message to the user and returns their answer.
	confirm := func(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		fmt.Println("asked:", message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithElicitationHandler(confirm))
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

A real handler shows `message` and the requested form to a user,
and returns `"accept"` with the form's values, `"decline"`, or `"cancel"`.
The client declares both modes of elicitation, form and URL, as Python
FastMCP does. A URL request has `params.Mode` set to `"url"` and the page
to open in `params.URL`; the handler opens it and returns `"accept"` once
the user has gone there, with no content.

### Sampling

When a tool, prompt, or resource read asks for a model completion, the client
calls the `client.WithSamplingHandler` handler, sends its answer back, and
retries the call, as it does for elicitation. The handler receives the
messages and the request's parameters, which hold the model preferences, and
returns an `*mcp.CreateMessageResult`. The client advertises the sampling
capability only when you give this option or
`client.WithSamplingToolsHandler`; the last one given is used. A handler for
`WithSamplingToolsHandler` also receives the tools the server offers the
model, and may answer with several content blocks. The client does not call a model
itself; the handler does. Protocol version 2026-07-28 deprecates sampling and
roots, and the SDK marks their types deprecated; they still work.

```go
// newSummarizer returns a server whose tool asks the client's model for a
// one-line summary, using the SDK's input request.
func newSummarizer() *fastmcp.Server {
	s := fastmcp.New("summarizer")
	s.MCP().AddTool(&mcp.Tool{Name: "summarize", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		answer, ok := req.Params.InputResponses["summary"]
		if !ok {
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"summary": &mcp.CreateMessageParams{
				MaxTokens: 50,
				Messages:  []*mcp.SamplingMessage{{Role: "user", Content: &mcp.TextContent{Text: "Summarize the meeting."}}},
			}}}, nil
		}
		// The server decodes every sampling answer as one that may hold
		// several content blocks, whichever handler produced it.
		result, ok := answer.(*mcp.CreateMessageWithToolsResult)
		if !ok {
			return nil, fmt.Errorf("unexpected sampling answer %T", answer)
		}
		return &mcp.CallToolResult{Content: result.Content}, nil
	})
	return s
}
```

```go
func ExampleWithSamplingHandler() {
	// The handler stands in for a model. A real client sends
	// messages to one and returns its answer.
	model := func(_ context.Context, messages []*mcp.SamplingMessage, _ *mcp.CreateMessageParams) (*mcp.CreateMessageResult, error) {
		if text, ok := messages[0].Content.(*mcp.TextContent); ok {
			fmt.Println("asked:", text.Text)
		}
		return &mcp.CreateMessageResult{
			Model:   "stub",
			Role:    "assistant",
			Content: &mcp.TextContent{Text: "Ship it on Friday."},
		}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newSummarizer().InMemory(), client.WithSamplingHandler(model))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "summarize", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// asked: Summarize the meeting.
	// Ship it on Friday. <nil>
}
```

### Roots

`client.WithRoots` gives the server the directories or other locations the
client works in. The client advertises the roots capability only when you
give this option. Protocol version 2026-07-28 has no roots list-changed
notification, because a server asks for the roots in each request that needs
them. `c.AddRoots` and `c.RemoveRoots` change the list, and the server sees
the change the next time it asks. Each root must be a `file://` URI, as the
protocol requires: `Connect` and `AddRoots` return an error that wraps
`client.ErrRootNotFile` for any other.

```go
// newRootLister returns a server whose tool lists the roots the client
// offers.
func newRootLister() *fastmcp.Server {
	s := fastmcp.New("rootlister")
	s.MCP().AddTool(&mcp.Tool{Name: "roots", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		answer, ok := req.Params.InputResponses["roots"].(*mcp.ListRootsResult)
		if !ok {
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"roots": &mcp.ListRootsParams{}}}, nil
		}
		var uris []string
		for _, root := range answer.Roots {
			uris = append(uris, root.URI)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(uris, " ")}}}, nil
	})
	return s
}
```

```go
func ExampleWithRoots() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newRootLister().InMemory(),
		client.WithRoots(&mcp.Root{URI: "file:///home/me/notes", Name: "notes"}))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "roots", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: file:///home/me/notes <nil>
}
```

```go
func ExampleErrRootNotFile() {
	_, err := client.Connect(context.Background(), newSummarizer().InMemory(),
		client.WithRoots(&mcp.Root{URI: "https://example.com/repo"}))
	fmt.Println(errors.Is(err, client.ErrRootNotFile))
	// Output: true
}
```

### Logs and progress

In protocol version 2026-07-28, a server sends log messages for a request
only when the request asks for them, and progress only when the request
carries a progress token. `client.WithLogHandler` makes the client ask for
messages at every level on each request, and `client.WithProgressHandler` makes it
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
func ExampleWithLogHandler() {
	// Log messages arrive on another goroutine, so the handler passes
	// them to the example through a channel.
	logs := make(chan *mcp.LoggingMessageParams, 2)
	onLog := func(_ context.Context, message *mcp.LoggingMessageParams) {
		logs <- message
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newImporter().InMemory(), client.WithLogHandler(onLog))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "import", ImportArgs{Files: 2}); err != nil {
		log.Fatal(err)
	}
	for range 2 {
		msg := <-logs
		// FastMCP puts the message in msg and the attributes in extra.
		if data, ok := msg.Data.(map[string]any); ok {
			extra, _ := data["extra"].(map[string]any)
			fmt.Println(msg.Level, data["msg"], extra["file"])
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
func ExampleWithProgressHandler() {
	// Progress notifications arrive on another goroutine, so the handler
	// passes them to the example through a channel.
	progress := make(chan string, 2)
	onProgress := func(_ context.Context, done, total float64, _ string) {
		progress <- fmt.Sprintf("%g of %g", done, total)
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newImporter().InMemory(), client.WithProgressHandler(onProgress))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "import", ImportArgs{Files: 2}); err != nil {
		log.Fatal(err)
	}
	for range 2 {
		fmt.Println(<-progress)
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

## Changes and subscriptions

A server that advertises `listChanged` for tools, prompts, or resources
tells the client when those lists change. `client.WithToolListChanged`,
`client.WithPromptListChanged`, and `client.WithResourceListChanged` set the
handlers. The client opens that subscription in the background after
`Connect` returns, and the server notifies only subscriptions it has
registered, so a change made in the first moments can be missed. The
example waits for the server's acknowledgement with a small extension. The
SDK drops its cached list before it calls the handler, so a list call made
from the handler sees the change.

```go
// ackWatcher is an extension that reports each subscription the server
// acknowledges. A client opens its subscriptions in the background, and the
// server notifies only the ones it has registered, so a program that must
// not miss a change waits for the acknowledgement first.
type ackWatcher struct{ acked chan struct{} }
```

```go
func (ackWatcher) Identifier() string { return "example/ack-watcher" }
```

```go
func (ackWatcher) Settings() map[string]any { return nil }
```

```go
func (w ackWatcher) Register(c *mcp.Client) {
	c.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "notifications/subscriptions/acknowledged" {
				select {
				case w.acked <- struct{}{}:
				default:
				}
			}
			return next(ctx, method, req)
		}
	})
}
```

```go
// newChangingServer returns an SDK server that tells clients when its
// tools, prompts, or resources change, and lets them subscribe to
// resources.
func newChangingServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "changing", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{ListChanged: true},
			Prompts:   &mcp.PromptCapabilities{ListChanged: true},
			Resources: &mcp.ResourceCapabilities{ListChanged: true, Subscribe: true},
		},
		SubscribeHandler:   func(context.Context, *mcp.SubscribeRequest) error { return nil },
		UnsubscribeHandler: func(context.Context, *mcp.UnsubscribeRequest) error { return nil },
	})
}
```

```go
// connectChanging connects a client to a new changing server. The returned
// channel receives once for each subscription the server acknowledges.
func connectChanging(opts ...client.Option) (*mcp.Server, *client.Client, <-chan struct{}) {
	return connectServer(newChangingServer(), opts...)
}
```

```go
// connectServer connects a client to s, as connectChanging does.
func connectServer(s *mcp.Server, opts ...client.Option) (*mcp.Server, *client.Client, <-chan struct{}) {
	acks := ackWatcher{acked: make(chan struct{}, 4)}
	opts = append(opts, client.WithExtension(acks))
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := s.Connect(context.Background(), serverEnd, nil); err != nil {
		log.Fatal(err)
	}
	c, err := client.Connect(context.Background(), clientEnd, opts...)
	if err != nil {
		log.Fatal(err)
	}
	return s, c, acks.acked
}
```

```go
func ExampleWithToolListChanged() {
	changed := make(chan struct{})
	s, c, subscribed := connectChanging(client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {
		changed <- struct{}{}
	}))

	<-subscribed
	s.AddTool(&mcp.Tool{Name: "late", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	<-changed

	tools, err := c.ListTools(context.Background())
	fmt.Println(len(tools), err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 <nil>
}
```

`c.Subscribe` asks for notifications when one resource changes, and
`client.WithResourceUpdated` sets the handler that receives them.
`c.Subscribe` returns `client.ErrSubscribeUnsupported` when the server does
not advertise `resources.subscribe`. `c.Unsubscribe` ends the subscription,
and closing the client ends all of them. `Subscribe` returns before the server confirms the subscription, with
the same consequence for a change made at once.

### When a stream ends

The list-changed stream and resource subscriptions share one
`subscriptions/listen` request, which ends when the server ends it or the
connection to it breaks. `client.WithListenEnded` sets a handler that the
client calls with the stream's params and the error it ended with, so a
program can tell that it no longer hears of changes. `c.ReopenListChanged`
opens the list-changed stream again, and `c.Subscribe` on a resource whose
stream ended subscribes again. Python FastMCP's `listen` raises
`SubscriptionLost` instead. These examples use `restarting`, a server in
the package's tests that refuses the client's first list-changed stream:

```go
func ExampleWithListenEnded() {
	ended := make(chan error, 1)
	// restarting(false) refuses the client's first list-changed stream, as
	// a server that restarts does.
	_, c, _ := connectServer(restarting(false),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {}),
		client.WithListenEnded(func(_ context.Context, _ *mcp.SubscriptionsListenParams, err error) {
			ended <- err
		}))

	fmt.Println(<-ended)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: calling "subscriptions/listen": restarting
}
```

```go
func ExampleClient_ReopenListChanged() {
	ended, changed := make(chan struct{}, 1), make(chan struct{})
	s, c, subscribed := connectServer(restarting(false),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {
			changed <- struct{}{}
		}),
		client.WithListenEnded(func(context.Context, *mcp.SubscriptionsListenParams, error) {
			ended <- struct{}{}
		}))

	<-ended
	if err := c.ReopenListChanged(); err != nil {
		log.Fatal(err)
	}
	<-subscribed
	s.AddTool(&mcp.Tool{Name: "late", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	<-changed
	fmt.Println("the tools changed")
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: the tools changed
}
```

`ReopenListChanged` returns `client.ErrNoListChangedStream` when the client
has no list-changed handler, and does nothing while the stream is open.

## Events

A server with the `io.modelcontextprotocol/events` extension, such as a
Python FastMCP server with `fastmcp-events` or a Go server with the
[`events`](events.md) package, delivers named events to
subscribers. As in Python FastMCP, a client opts in: `client.WithEventsExtension`
declares the extension, and `c.SubscribeEvents` returns an error that wraps
`client.ErrEventsNotNegotiated` without it, or when the server does not
advertise the extension. `c.SubscribeEvents` subscribes to one event
name, with the arguments the event takes and a cursor to resume from
(`""` for new events only), and returns once the server has confirmed the
subscription. Events arrive on the channel of `sub.Events`, which closes
when the subscription ends; `sub.Err` says why it ended, and `sub.Close`
ends it. `c.Close` ends every subscription, and every task poll the
client is running, with an error that wraps `mcp.ErrConnectionClosed`.
Event subscriptions need a transport the client can read raw messages
from, as background tasks do.

```go
// newEventServer returns a server with the events extension of
// events_test.go. Its "builds" stream sends events 1 to the argument
// count, with event n at cursor "c<n>", and stays open; "finite" sends
// one event and ends; "revoked" ends with an error; "flood" sends more
// events than a subscription holds. "polled" offers only polls: from
// cursor "p0", events 1 and 2 at cursor "p2".
func newEventServer() *fastmcp.Server {
	s := fastmcp.New("events", fastmcp.WithExtension(eventFeed{}))
	if err := s.Start(context.Background()); err != nil {
		log.Fatal(err)
	}
	return s
}
```

```go
func ExampleClient_SubscribeEvents() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	sub, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 2}, "")
	if err != nil {
		log.Fatal(err)
	}
	for range 2 {
		event := <-sub.Events()
		fmt.Println(event.Name, string(event.Data), event.Cursor)
	}
	sub.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// builds {"n":1} c1
	// builds {"n":2} c2
}
```

Each `*client.Event` carries its own `Cursor`. To resume after a
subscription ends, subscribe again from `sub.Cursor()` once `Events` is
drained, or from the cursor of the last event you handled. `sub.Truncated`
reports that the server no longer held some events the cursor asked for.

```go
func ExampleEvent_cursor() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	first, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 3}, "")
	if err != nil {
		log.Fatal(err)
	}
	handled := <-first.Events()
	first.Close()

	// While events wait unread, resume after the last event handled.
	next, err := c.SubscribeEvents(ctx, "builds", map[string]any{"count": 3}, handled.Cursor)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("resumed after", handled.Cursor)
	next.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: resumed after c1
}
```

The client holds 1024 events for a subscription's reader. A reader that
falls further behind ends the subscription with
`client.ErrEventBacklogFull`, as Python FastMCP's `EventBacklogFullError`
does, because the client reads every message of a connection in one place
and a slow reader would hold up the others.

`c.ListEvents` returns the server's event types, every page of
`events/list`, as `[]*client.EventType` with each type's `Delivery`.
`c.SubscribeEvents` lists them first and chooses the delivery as Python
FastMCP's `subscribe_events` does: an `events/stream` request held open
when the type offers `push`, and `events/poll` requests otherwise, or when
the server refuses the stream as Unsupported (`-32026`).

```go
func ExampleClient_ListEvents() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	types, err := c.ListEvents(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, et := range types {
		if et.Name == "builds" || et.Name == "polled" {
			fmt.Println(et.Name, et.Delivery)
		}
	}
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// builds [poll push]
	// polled [poll]
}
```

A polled subscription waits the `nextPollMs` the server asks for, and at
least a second, between polls, and polls again at once while the server
says it has more. The reader sets the pace: the client sends the next
poll once the reader has taken the last batch. The cursor moves with the
last event of each batch, so a reader that stops partway through a batch
resumes from its start, and the client drops the events it delivered
before by ID.

```go
func ExampleEventType() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newEventServer().InMemory(), client.WithEventsExtension())
	if err != nil {
		log.Fatal(err)
	}

	// The event type "polled" offers no push delivery, so the subscription
	// polls.
	sub, err := c.SubscribeEvents(ctx, "polled", nil, "p0")
	if err != nil {
		log.Fatal(err)
	}
	for range 2 {
		event := <-sub.Events()
		fmt.Println(event.ID, event.Cursor)
	}
	sub.Close()
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// 1 p0
	// 2 p2
}
```

Over HTTP, each `events/stream` and `events/poll` request carries the
event name in `Mcp-Name`, and each argument that the event type's input
schema marks with `x-mcp-header` in an `Mcp-Param-<token>` header, with
values that are not printable ASCII wrapped as `=?base64?...?=`, as
Python FastMCP sends them. `c.ListEvents` drops an event type whose
`x-mcp-header` annotations break the specification's rules, and logs a
warning. When the server answers that a request's headers do not match
(`-32020`), the client lists the event types again and retries once.

The client keeps a subscription's stream alive as Python FastMCP does.
The server has 90 seconds to start a stream, and after that a stream that
sends nothing for three heartbeats counts as dead. A dead stream, or one
cut off, as when an HTTP response ends before its result, is opened again
from the cursor after a backoff of about 1, 2, 4, and 8 seconds, with
jitter, up to four times in a row; a stream that delivered new events or
lived 10 seconds resets the count. A `-32000` error from the server,
which Python FastMCP's SDK reports for a closed stream, also opens the
stream again. The client
drops the events a new stream sends again, by the IDs of the last 1024
events. A `terminated` frame, a full backlog, any other error response
from the server, a closed connection, or any other transport error ends
the subscription, as in Python FastMCP. The client logs each `error` frame and
each reconnect as a warning, to the SDK client's `Logger` or
`slog.Default()`.

## Complete arguments

`c.Complete` asks the server for completions of one argument of a prompt or
resource template. It takes a reference to the prompt or template, the
argument's name and the value typed so far, and the values already chosen for
the other arguments, which may be nil.

```go
func ExampleClient_Complete() {
	s := mcp.NewServer(&mcp.Implementation{Name: "completer", Version: "1"}, &mcp.ServerOptions{
		CompletionHandler: func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
			return &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{
				Values: []string{"golang", "gopher"},
			}}, nil
		},
	})
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := s.Connect(context.Background(), serverEnd, nil); err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	c, err := client.Connect(ctx, clientEnd)
	if err != nil {
		log.Fatal(err)
	}

	ref := &mcp.CompleteReference{Type: "ref/prompt", Name: "review"}
	res, err := c.Complete(ctx, ref, "topic", "go", nil)
	fmt.Println(res.Completion.Values, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: [golang gopher] <nil>
}
```

## Instructions and capabilities

`c.Instructions` returns the instructions the server sent, or an empty string.
`c.Capabilities` returns the capabilities the server declared, including its
extensions.

```go
func ExampleClient_Instructions() {
	s := fastmcp.New("notes", fastmcp.WithInstructions("Search before you create."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Instructions())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: Search before you create.
}
```

## Extensions and middleware

A `client.Extension` is a protocol extension the client opts into, as
Python FastMCP's `ClientExtension` is. It names itself and the settings the
client declares in its capabilities, and its `Register` method receives the
SDK client before connecting, to add custom methods with
`mcp.AddSendingCustomMethod` or middleware with `AddSendingMiddleware` and
`AddReceivingMiddleware`. `client.WithExtension` adds one.
`client.WithMiddleware` adds sending middleware without declaring anything;
middleware given earlier runs first. Embed `client.BaseExtension` in an
extension's type to get defaults for everything except `Identifier`, so a
method added to `Extension` later does not break your type.

```go
// minimalExtension names itself and takes the defaults for the rest.
type minimalExtension struct{ client.BaseExtension }
```

```go
func (minimalExtension) Identifier() string { return "acme/minimal" }
```

```go
func ExampleBaseExtension() {
	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory(), client.WithExtension(minimalExtension{}))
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

```go
// auditExtension declares the extension "acme/audit" and tags every request
// with the name of the person acting.
type auditExtension struct{ actor string }
```

```go
func (auditExtension) Identifier() string { return "acme/audit" }
```

```go
func (auditExtension) Settings() map[string]any { return map[string]any{"level": "full"} }
```

```go
func (e auditExtension) Register(c *mcp.Client) {
	c.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if params := req.GetParams(); params != nil {
				// Copy the map, because the caller's params may share it.
				meta := mcp.Meta{"acme/actor": e.actor}
				maps.Copy(meta, params.GetMeta())
				params.SetMeta(meta)
			}
			return next(ctx, method, req)
		}
	})
}
```

```go
func ExampleExtension() {
	// A tool that reports who the request says is acting.
	s := fastmcp.New("notes")
	s.MCP().AddTool(&mcp.Tool{Name: "whoami", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		actor := fmt.Sprint(req.Params.GetMeta()["acme/actor"])
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: actor}}}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithExtension(auditExtension{actor: "ada"}))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: ada <nil>
}
```

## Skills

`c.ListSkills`, `c.GetSkill`, and `c.ReadSkill` read the skills a server
serves under the `io.modelcontextprotocol/skills` extension. They return
`client.ErrNoSkillsExtension` when the server does not advertise it.
[Skills](skills.md) covers them.

## Reach the SDK

`c.Session` returns the SDK's `*mcp.ClientSession`, for any request this
package does not wrap. `client.WithClientOptions` receives the SDK's
`*mcp.ClientOptions`, so you can set a field this package has no option for:

```go
func ExampleOption() {
	// An Option is what each of the With options returns.
	// WithClientOptions makes one that can set any field of the SDK's
	// client options.
	withSDKLogger := client.WithClientOptions(func(o *mcp.ClientOptions) {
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
