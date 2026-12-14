---
title: Context
description: Log to the client, report progress, and read the request's ID, headers, _meta, and client from a handler's context, and call the server's own components.
---

A handler sometimes needs more than its arguments. A long import should
tell the user how far it has got, a tool should log what it did where the
client can see it, and a server behind a gateway may need a header that the
gateway added. In FastMCP for Go, each of these is a function that takes the
`context.Context` your handler receives.

Every handler in FastMCP for Go has `context.Context` as its first
parameter, whether it serves a [tool](tools.md), a
[resource](resources.md), or a [prompt](prompts.md). The server puts the
request it is handling into that context, and these functions read it:

| Function | What it does |
| --- | --- |
| `fastmcp.Logger(ctx)` | Returns a `*slog.Logger` whose records go to the client. |
| `fastmcp.Progress(ctx, progress, total, message)` | Sends a progress notification. |
| `fastmcp.RequestID(ctx)` | Returns the JSON-RPC ID of the request. |
| `fastmcp.Headers(ctx)` | Returns a copy of the HTTP headers of the request, without credentials. |
| `fastmcp.AllHeaders(ctx)` | Returns a copy of every HTTP header of the request, credentials included. |
| `fastmcp.SetState` and `fastmcp.State` | Keep values between the rounds of a call that asks for input. [Elicitation](elicitation.md) covers them. |
| `fastmcp.LoggerNamed(ctx, name)` | Like `Logger`, with a name the client sees as the notification's `logger`. |
| `fastmcp.RequestMeta(ctx)`, `fastmcp.ClientID(ctx)`, `fastmcp.ProtocolVersion(ctx)` | Read the request's `_meta`, its `client_id` key, and its protocol version. |
| `fastmcp.ClientCapabilities(ctx)`, `fastmcp.ClientExtension(ctx, id)`, `fastmcp.ClientSupportsExtension(ctx, id)` | Read what the client declared, and the settings of one extension. |
| `fastmcp.Transport(ctx)` | Returns `"stdio"`, `"streamable-http"`, or `"memory"`. |
| `fastmcp.AccessToken(ctx)` | Returns the verified bearer token. [Authentication](auth.md) covers it. |
| `fastmcp.ServerFrom(ctx)`, `fastmcp.Session(ctx)`, `fastmcp.MasksErrorDetails(ctx)` | Return the server handling the request, the SDK session it arrived on, and whether the server masks error details. |
| `fastmcp.SendNotification(ctx, method, params)` | Sends a notification on the request's stream. |
| `fastmcp.ListTools`, `ListResources`, `ListResourceTemplates`, `ListPrompts`, `ReadResource`, `GetPrompt` | Call the server's own components, as a client would. |

Work that runs after its request has ended, such as a background task,
reads the request from a snapshot instead; [Extending](extending.md#after-the-request)
covers `Snapshot` and `Detach`.

Outside a request, as in a unit test that calls a handler function
directly, each function that reads or sends does nothing: `Logger` discards
every record, `Progress` sends nothing, `RequestID`, `ClientID`,
`ProtocolVersion`, and `Transport` return `""`, `Headers`, `AllHeaders`, and
`RequestMeta` return nil, and `State` finds nothing. A handler can call
them unconditionally. The functions that need a request to run, `SendNotification`
and the calls on the server's own components, return `fastmcp.ErrNoRequest`.

## Logging

`fastmcp.Logger` returns a standard `log/slog` logger. Each record becomes a
`notifications/message` notification to the client. The notification's
`data.msg` holds the message. Its `data.extra` holds the attributes,
including groups, or `null` if there are none. An attribute named `msg`
appears under `data.extra.msg` and leaves the message intact.

```go
type ImportArgs struct {
	Source string `json:"source" jsonschema:"Where to import contacts from"`
}

func importContacts(ctx context.Context, in ImportArgs) (string, error) {
	fastmcp.Logger(ctx).Info("importing contacts", "source", in.Source)
	return "imported 3 contacts", nil
}
```

The client decides whether it wants log messages, and from which level, on
each request: it sets the `io.modelcontextprotocol/logLevel` key in the
request's `_meta`. A client that sends no level receives nothing. The
FastMCP for Go client asks for every level when you give it a log handler
with `client.WithLogHandler`. In a test, `fastmcptest.NewRecorder` collects the
messages and `Wait` blocks until they arrive, because notifications come in
on their own goroutine:

```go
func ExampleLogger_client() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "import_contacts", importContacts)

	ctx := context.Background()
	rec := fastmcptest.NewRecorder()
	c, err := client.Connect(ctx, s.InMemory(), rec.Options()...)
	if err != nil {
		panic(err)
	}

	if _, err := c.CallTool(ctx, "import_contacts", ImportArgs{Source: "crm"}); err != nil {
		panic(err)
	}
	if err := rec.Wait(ctx, 1); err != nil {
		panic(err)
	}
	entry := rec.Logs()[0]
	data, _ := entry.Data.(map[string]any)
	extra, _ := data["extra"].(map[string]any)
	fmt.Println(entry.Level, data["msg"], extra["source"])
	_ = c.Close()
	// Output: info importing contacts crm
}
```

`fastmcp.LoggerNamed` sets the name the client sees as the `logger` field of
each notification. The levels beyond `slog`'s four are go-sdk's
`mcp.LevelNotice`, `mcp.LevelCritical`, `mcp.LevelAlert`, and
`mcp.LevelEmergency`; log at one with `Logger(ctx).Log(ctx, mcp.LevelNotice, "...")`.

These records are for the client. The server's own messages, such as the
errors that `fastmcp.WithMaskErrorDetails` hides from clients, go to the
logger you pass to `fastmcp.WithLogger`; see [Running](running.md).

## Progress

`fastmcp.Progress` reports how far a long operation has got. Pass the
amount done, the total, and a message. A total of 0 means the total is
unknown, and an empty message is left out.

```go
func syncContacts(ctx context.Context, _ struct{}) (string, error) {
	pages := []string{"A-H", "I-P", "Q-Z"}
	for i, page := range pages {
		fastmcp.Progress(ctx, float64(i+1), float64(len(pages)), "synced "+page)
	}
	return "synced", nil
}
```

A client asks for progress by sending a progress token with its request.
When there is no token, `Progress` does nothing, so a handler can report
progress without checking. The FastMCP for Go client sends a token with
every tool call, prompt, and resource read when you give it a progress
handler with `client.WithProgressHandler`:

```go
func ExampleProgress() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "sync_contacts", syncContacts)

	ctx := context.Background()
	rec := fastmcptest.NewRecorder()
	c, err := client.Connect(ctx, s.InMemory(), rec.Options()...)
	if err != nil {
		panic(err)
	}

	if _, err := c.CallTool(ctx, "sync_contacts", nil); err != nil {
		panic(err)
	}
	if err := rec.Wait(ctx, 3); err != nil {
		panic(err)
	}
	for _, p := range rec.Progress() {
		fmt.Printf("%v/%v %s\n", p.Progress, p.Total, p.Message)
	}
	_ = c.Close()
	// Output:
	// 1/3 synced A-H
	// 2/3 synced I-P
	// 3/3 synced Q-Z
}
```

Progress is advisory: a notification that fails to send does not fail the
handler.

## Request ID

`fastmcp.RequestID` returns the JSON-RPC ID of the request being handled,
as a string. Put it in your own logs to match a server-side record to the
call a client made.

```go
func ExampleRequestID() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		return "request " + fastmcp.RequestID(ctx), nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}

	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	fmt.Println(got, err)
	fmt.Printf("%q\n", fastmcp.RequestID(context.Background()))
	_ = c.Close()
	// Output:
	// request 2 <nil>
	// ""
}
```

## What the client sent

A 2026-07-28 client repeats its protocol version, its capabilities, and
its identity in the `_meta` of every request, because the connection has
no handshake to carry them. `fastmcp.RequestMeta` returns a copy of that
`_meta`, with anything else the client put in it. The copy is shallow, so
treat nested values as read-only.

```go
func ExampleRequestMeta() {
	snap := fastmcp.RequestSnapshot{Meta: map[string]any{"trace": "abc-123"}}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	fmt.Println(fastmcp.RequestMeta(ctx)["trace"])
	// Output: abc-123
}
```

`fastmcp.ClientID` reads the `client_id` key of `_meta`, as Python
FastMCP's `ctx.client_id` does. It is a label the client chooses, not an
identity: the OAuth client a token was issued to is the `ClientID` field of
`fastmcp.AccessToken(ctx)`. `fastmcp.ProtocolVersion` returns the version
the request was made with.

`fastmcp.ClientCapabilities` returns what the client declared, and an
extension is one of those capabilities. `fastmcp.ClientExtension` returns
the settings the client declared for one extension and whether it declared
it at all; `fastmcp.ClientSupportsExtension` answers only the second
question:

```go
func ExampleClientExtension() {
	caps := &mcp.ClientCapabilities{Extensions: map[string]any{"io.example/charts": map[string]any{"theme": "dark"}}}
	snap := fastmcp.RequestSnapshot{ClientCapabilities: caps}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	settings, declared := fastmcp.ClientExtension(ctx, "io.example/charts")
	_, other := fastmcp.ClientExtension(ctx, "io.example/maps")

	fmt.Println(settings["theme"], declared, other)
	// Output: dark true false
}
```

Because capabilities arrive with each request, a tool can return a richer
result to a client that declared an extension and a plain one to a client
that did not, even when the two are served by the same process.

## Transport

`fastmcp.Transport` returns how the client reached the server: `"stdio"`
for `Run` over standard input and output, `"streamable-http"` for
`Handler` and `Run` over HTTP, and `"memory"` for a client connected
through `InMemory`. Python FastMCP reports the first two and nothing for an
in-memory client. It returns `""` for a server connected to a transport of
your own through `MCP()`.

```go
s := fastmcp.New("where")
fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
	return "reached over " + fastmcp.Transport(ctx), nil
})
```

## The server and the connection

`fastmcp.ServerFrom` returns the server that is handling the request, so
code that a middleware layer or an extension runs can reach it without
holding a reference. `fastmcp.Session` returns the SDK's
`*mcp.ServerSession`, for what this package has no function for. Over a
2026-07-28 connection a session lasts for one request.

`fastmcp.MasksErrorDetails` reports whether that server was built with
`WithMaskErrorDetails`, so a middleware layer that writes errors where a
client can read them can hide details exactly when the server does. A
context from `Detach` made inside a request keeps the server, so both
functions still answer there.

`fastmcp.SendNotification` writes a JSON-RPC notification on the stream of
the request being handled, which is the only way from the server to the
client on a connection with no session. The notification must be related
to the request, because there is nowhere else to send it, and the call
returns an error once the handler has returned.

## Calling the server's own components

A handler sometimes needs what another component produces: a tool that
builds its answer from a resource, or a prompt that embeds a document.
`ReadResource` and `GetPrompt` call the server as a client would, through
the middleware chain, to the server's own components and then its
providers:

```go
func userPage(ctx context.Context) (string, error) {
	result, err := fastmcp.ReadResource(ctx, "app://users/ada")
	if err != nil {
		return "", err
	}
	return result.Contents[0].Text, nil
}
```

```go
func renderedGreeting(ctx context.Context) (string, error) {
	result, err := fastmcp.GetPrompt(ctx, "greet", map[string]string{"who": "Ada"})
	if err != nil {
		return "", err
	}
	text, _ := result.Messages[0].Content.(*mcp.TextContent)
	return text.Text, nil
}
```

An unknown URI or prompt returns an error that wraps `fastmcp.ErrNotFound`.
A component's own failure comes back as the error it returned, unmasked,
because the caller is the server and not a client. A resource, prompt,
or tool that asks the client for input returns a `fastmcp.NeedInput`
error: a handler that returns it passes the requests on to its client,
and the retry sends the client's answers back to the component, as
Python FastMCP passes `input_required` through.

`ListTools`, `ListResources`, `ListResourceTemplates`, and `ListPrompts`
return the whole list a client would see, with no paging, after every
middleware layer has changed it. A layer that hides a component from
clients hides it here too. Python FastMCP's `ctx.list_resources` and
`ctx.list_prompts` are the same calls.

An in-process call inherits the caller's context values, headers and
session. Use `context.WithValue` to pass a value to the components you call.
The middleware and providers for that call get fresh `fastmcp.SetState`
values. They cannot read or replace the values the calling handler saved
for its next [input round](elicitation.md#sealed-request-state).

These calls run the middleware chain, so a layer that calls one of them
while handling the same method calls itself. Calls nest at most 32 deep and
then fail, so a resource that reads itself gets an error. After
`Server.Shutdown` begins, every one of these calls returns
`fastmcp.ErrShutdown`, including a call from a context that `Detach` kept
past its request; `Start` allows them again. A layer that only
needs to find one component uses `LookupTool`, `LookupResource`,
`LookupResourceTemplate`, or `LookupPrompt`, which skip the middleware.

## HTTP headers

When the server runs over HTTP, `fastmcp.Headers` returns the headers of the
request being handled. Use it for values that a client or a gateway in
front of the server adds to every request, such as a tenant or a trace ID.
Over stdio and in memory there are no headers, and `Headers` returns nil.

This example uses an HTTP client that adds an `X-Tenant` header to every
request:

```go
type tenantHeader struct{ tenant string }

func (h tenantHeader) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Tenant", h.tenant)
	return http.DefaultTransport.RoundTrip(req)
}
```

```go
func ExampleHeaders() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "tenant", func(ctx context.Context, _ struct{}) (string, error) {
		return "tenant " + fastmcp.Headers(ctx).Get("X-Tenant"), nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: tenantHeader{tenant: "acme"}}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "tenant", nil))
	_ = c.Close()
	// Output: tenant acme <nil>
}
```

`Headers` leaves out what is unsafe to pass on to another service, so a
handler that forwards `Headers(ctx)` to a downstream call does not leak the
caller's credentials: `Authorization`, `Cookie`, `Proxy-Authorization`, the
other proxy and hop-by-hop headers (`Connection`, `Transfer-Encoding`,
`Upgrade`, `Te`, `Keep-Alive`, `Expect`, `Proxy-Authenticate`,
`Proxy-Connection`), and `Host`, `Content-Length`, `Content-Type`,
`Accept`, and `Mcp-Session-Id`. These are the headers Python FastMCP's
`get_http_headers` removes by default. `AllHeaders` returns all of them,
for a handler that has to read a credential. Both return copies, so
changing the result does not change the request. This example sends a
bearer token from the client:

```go
// bearerToken adds an Authorization header to every request a client sends.
type bearerToken struct{ token string }

func (h bearerToken) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+h.token)
	return http.DefaultTransport.RoundTrip(req)
}
```

```go
func ExampleAllHeaders() {
	s := fastmcp.New("contacts")
	fastmcp.AddTool(s, "credential", func(ctx context.Context, _ struct{}) (string, error) {
		return fmt.Sprintf("Headers: %q, AllHeaders: %q",
			fastmcp.Headers(ctx).Get("Authorization"), fastmcp.AllHeaders(ctx).Get("Authorization")), nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearerToken{token: "s3cret"}}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}

	fmt.Println(client.CallToolAs[string](ctx, c, "credential", nil))
	_ = c.Close()
	// Output: Headers: "", AllHeaders: "Bearer s3cret" <nil>
}
```

The server does not authenticate anyone. A header is whatever the client
sent, so do not treat it as proof of identity unless something in front of
the server checked it.
