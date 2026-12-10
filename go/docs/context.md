---
title: Context
description: Log to the client, report progress, and read the request's ID and HTTP headers from a handler's context.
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

Work that runs after its request has ended, such as a background task,
reads the request from a snapshot instead; [Extending](extending.md#after-the-request)
covers `Snapshot` and `Detach`.

Outside a request, as in a unit test that calls a handler function
directly, each function does nothing: `Logger` discards every record,
`Progress` sends nothing, `RequestID` returns `""`, `Headers` and `AllHeaders` return nil,
and `State` finds nothing. A handler can call them unconditionally.

## Logging

`fastmcp.Logger` returns a standard `log/slog` logger. Each record becomes a
`notifications/message` notification to the client, with the message and
attributes as its data:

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
with `client.WithLogging`. In a test, `fastmcptest.NewRecorder` collects the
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
	fmt.Println(entry.Level, data["msg"], data["source"])
	_ = c.Close()
	// Output: info importing contacts crm
}
```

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
handler with `client.WithProgress`:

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
