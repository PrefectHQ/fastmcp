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
which is where TLS settings and timeouts go. `client.WithTransport` changes
any other field of the SDK's `mcp.StreamableClientTransport`, such as
`MaxRetries` or `DisableStandaloneSSE`.

#### Headers and authentication

`client.WithHeader` sends a header with every request, and
`client.WithBearerToken` sends `Authorization: Bearer <token>`. They add to
the requests of the `*http.Client` you give, in either order, and leave that
client unchanged. They are sent only to the origin of the URL you pass to
`client.HTTP`, so a redirect to another origin does not carry a token.
`WithHeader` ignores `Accept`, `Content-Type`, and every `Mcp-` header, which
the protocol and the SDK set. A gateway in front of the server, in these examples, answers
401 to a request without the token:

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
`client.WithCapabilities` declares capabilities that no handler option
implies, such as experimental ones. A handler option declares its capability
only when the value leaves it unset, so a value you pass wins; the one
addition inside a value is the `tools` of sampling, which `WithSamplingTools`
fills in. The value you pass is not changed.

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

### Sampling

When a tool, prompt, or resource read asks for a model completion, the client
calls the `client.WithSampling` handler, sends its answer back, and retries
the call, as it does for elicitation. The handler receives the messages and
preferences in `req.Params` and returns an `*mcp.CreateMessageResult`. The
client advertises the sampling capability only when you give this option or
`client.WithSamplingTools`; the last one given is used. A handler for
`WithSamplingTools` also receives the tools the server offers the model, and
may answer with several content blocks. The client does not call a model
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
func ExampleWithSampling() {
	// The handler stands in for a model. A real client sends
	// req.Params.Messages to one and returns its answer.
	model := func(_ context.Context, req *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
		if text, ok := req.Params.Messages[0].Content.(*mcp.TextContent); ok {
			fmt.Println("asked:", text.Text)
		}
		return &mcp.CreateMessageResult{
			Model:   "stub",
			Role:    "assistant",
			Content: &mcp.TextContent{Text: "Ship it on Friday."},
		}, nil
	}

	ctx := context.Background()
	c, err := client.Connect(ctx, newSummarizer().InMemory(), client.WithSampling(model))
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
the change the next time it asks.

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
	acks := ackWatcher{acked: make(chan struct{}, 4)}
	opts = append(opts, client.WithExtension(acks))
	s := newChangingServer()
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
