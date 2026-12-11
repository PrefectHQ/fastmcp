---
title: Extending
description: Add protocol extensions with their own methods and lifespan, serve components from providers, and run handlers after the request has ended.
---

Most servers need only [tools](tools.md), [resources](resources.md), and
[prompts](prompts.md). This page is for code that extends the server
itself: a protocol extension such as background tasks, a source of
components that the server does not register one by one, or work that runs
after the request that started it has ended.

## Extensions

An extension is an opt-in bundle of protocol behavior with a reverse-DNS
identifier, as SEP-2133 describes and Python FastMCP's `ServerExtension`
implements. Register one with `fastmcp.WithExtension`. An extension can
contribute four things:

| Method | What it contributes |
| --- | --- |
| `Settings` | The value the server advertises at `capabilities.extensions[identifier]` in the discover result. |
| `Methods` | Custom JSON-RPC methods, each built with `fastmcp.CustomMethod`. |
| `InterceptToolCall` | A wrapper around every `tools/call`, after the server's middleware and before the tool. |
| `Start` and `Stop` | A lifespan, for a worker or a connection the extension owns. |

Embed `fastmcp.BaseExtension` and override only what the extension needs;
`Identifier` is the one method every extension writes. Later versions may
add methods to `Extension`, with defaults on `BaseExtension`, so an
extension that embeds it keeps compiling. This extension
counts tool calls and answers a custom method with the count:

```go
// auditExtension counts tool calls and serves the count at audit/count.
// Tool calls run concurrently, so the count is atomic.
type auditExtension struct {
	fastmcp.BaseExtension
	calls atomic.Int64
}

func (*auditExtension) Identifier() string { return "com.example/audit" }

func (*auditExtension) Settings() map[string]any { return map[string]any{"version": 1} }

func (a *auditExtension) Methods() []fastmcp.Method {
	return []fastmcp.Method{fastmcp.CustomMethod("audit/count", a.count)}
}

type countParams struct{ mcp.ParamsBase }

type countResult struct {
	mcp.ResultBase
	Calls int64 `json:"calls"`
}

func (a *auditExtension) count(context.Context, *countParams) (*countResult, error) {
	return &countResult{Calls: a.calls.Load()}, nil
}

func (a *auditExtension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	a.calls.Add(1)
	return next(ctx, req)
}
```

Clients see the settings in the discover result:

```go
audit := &auditExtension{}
s := fastmcp.New("audited", fastmcp.WithExtension(audit))
fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })
```

A custom method's handler gets the request in its context, so `Headers`,
`Logger`, `Progress`, `RequestID`, and `ClientCapabilities` work there as
they do in a tool. A custom method cannot replace a standard one such as
`tools/call`; use `InterceptToolCall` to change what a tool call does.
`fastmcp.New` panics when an extension's identifier is empty or repeated,
or when two extensions serve the same method.

### Intercepting tool calls

`InterceptToolCall` receives the `tools/call` request and `next`, which
runs the rest of the interceptors and then the tool. An interceptor can
call `next` and return its result, return a result of its own without
calling it, or keep `next` and call it later, as a task extension does
when it answers with a task and runs the tool in the background. The
result can be any type that embeds `mcp.ResultBase`; the SDK sends it as
it is. When several extensions intercept, the one registered first runs
outermost.

### Lifespan

The server calls each extension's `Start` before it serves, in
registration order, and its `Stop` after every handler has returned, in
reverse order. Providers have the same lifespan: they start after the
extensions and stop before them. `Run` does both. A program that serves `Handler` inside its
own HTTP server, or `InMemory` in a test, calls `Start` and `Shutdown`
itself:

```go
s := fastmcp.New("worker", fastmcp.WithExtension(workerExtension{}))
ctx := context.Background()

// A program that serves s.Handler() or s.InMemory() itself starts
// and stops the extensions around serving; Run does this on its own.
if err := s.Start(ctx); err != nil {
	log.Fatal(err)
}
c, err := client.Connect(ctx, s.InMemory())
if err != nil {
	log.Fatal(err)
}
_ = c.Close()
if err := s.Shutdown(ctx); err != nil {
	log.Fatal(err)
}
```

When one extension or provider fails to start, the server stops those
that started and `Run` returns the error without serving.

`Shutdown` waits for the handlers that are running before it stops
anything. When its context ends first, it stops waiting, stops the
extensions and providers anyway, and returns the context's error, as
`http.Server.Shutdown` does. A `Start` called while a `Shutdown` is in
progress waits for it to finish, or until its own context ends.

[Skills](skills.md) are served by an extension of this kind, which
`AddSkill` registers with the first skill.

## Providers

A provider serves components that the server does not hold in its own
registry, such as the tools of another server or of an API description.
The server asks its providers on every request, so what a provider serves
can change at any time, and `AddProvider` works while the server is
serving. Embed `fastmcp.BaseProvider` and override the methods for the
kinds of component the provider serves. Later versions may add methods to
`Provider`, with defaults on `BaseProvider`, so a provider that embeds it
keeps compiling. This provider serves one tool:

```go
// shoutProvider serves one tool, shout, that it builds on every request,
// as a provider backed by a remote server or a database would.
type shoutProvider struct{ fastmcp.BaseProvider }

func (shoutProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{
		Name:        "shout",
		Description: "Repeat the text in capitals.",
		InputSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"text": {Type: "string"}}},
	}}, nil
}

func (shoutProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "shout" {
		return nil, false, nil
	}
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return nil, true, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.ToUpper(args.Text)}}}, true, nil
}
```

The server's own components come first, including any added directly
through `MCP()`, and then each provider's, in the order the providers were
added. The list methods merge them in that order, keep the first component
of each name or URI, sort by it, and page the result with the page size
from `WithPageSize`. A provider whose list fails is left out of that list,
and the server logs a warning. A call, read, or get goes to the server's
own component when it has one, and otherwise to the first provider that
reports it served the request, so the component a list shows is the one
that runs.

A provider that opens a connection or another resource does it in `Start`
and closes it in `Stop`, which the server calls with the extensions'
lifespan, described above. `Start` starts only the providers added before
it runs.

The server does not validate a provider tool's arguments against its input
schema, and does not check its `Mcp-Param-*` headers; the provider does.

## Changing what the server serves

Components can be added and removed while the server is serving.
`AddTool`, `AddResource`, `AddResourceTemplate`, `AddPrompt`, and
`AddProvider` add them, and `RemoveTool`, `RemoveResource`,
`RemoveResourceTemplate`, and `RemovePrompt` remove one that was added
through this package and report whether there was one. A resource template
is removed by the template string it was registered with. A component added
directly through `MCP()` is removed with the SDK's own `Remove*` methods.

```go
func ExampleServer_RemovePrompt() {
	s := fastmcp.New("prompts")
	fastmcp.AddPrompt(s, "greet", plainPrompt)

	fmt.Println(s.RemovePrompt("greet"), s.RemovePrompt("greet"))
	// Output: true false
}
```

A client that opened a `subscriptions/listen` stream for list changes, which
the client package does when it has a `WithToolListChanged`,
`WithPromptListChanged`, or `WithResourceListChanged` handler, receives
`notifications/tools/list_changed`, `.../prompts/list_changed`, or
`.../resources/list_changed` after each of those calls. The SDK waits 10
milliseconds before it sends one, so changes made close together produce
one notification. Adding a provider notifies for every list.

What a provider serves can change without the server hearing of it, such as
when the upstream server of a proxy adds a tool. The provider, or the code
that watches the upstream, calls `NotifyToolsChanged`,
`NotifyPromptsChanged`, or `NotifyResourcesChanged` on the server, as
Python FastMCP's `notify_tools_changed` and its siblings do. The server
makes the SDK send the notification by adding and removing a placeholder
component named `fastmcp.list-changed`, which no list shows and no call can
reach, so the SDK keeps sending the notifications over its own listen
streams, with their keep-alives.

A client subscribes to one resource's updates with `Client.Subscribe`,
which opens a listen stream for that URI; the server advertises
`resources.subscribe` and accepts any URI. When the resource's content changes, call
`NotifyResourceUpdated(ctx, uri)`. It matches the URI exactly, so pass it as
clients see it, and it sends `notifications/resources/updated` to the
clients subscribed to that URI. It returns no error when nobody is
subscribed.

## After the request

A handler normally reads its request from the context the server passes
it. Work that runs after the request has ended, such as a background task,
needs a copy. `fastmcp.Snapshot` takes one: the request's ID and method,
its `_meta`, its HTTP headers, the client's capabilities, and the access
token it was authenticated with, in a `RequestSnapshot` that marshals to
JSON. `fastmcp.Detach` serves a handler from a snapshot, and
sends what the handler logs and reports to a `RequestSink`:

```go
// A task runner keeps a snapshot of the request that started the
// task, then runs the task later from it.
snap := fastmcp.RequestSnapshot{ID: "42", Header: http.Header{"X-Tenant": {"acme"}}}
sink := fastmcp.RequestSink{Progress: printProgress}
ctx := fastmcp.Detach(context.Background(), snap, sink)

fmt.Println(fastmcp.RequestID(ctx), fastmcp.Headers(ctx).Get("X-Tenant"))
fastmcp.Progress(ctx, 1, 2, "halfway")
```

A tool that an interceptor runs through `next` with this context reads the
snapshot too, and `Elicit` checks the snapshot's capabilities. The
snapshot's headers and access token are credentials, so store it as
carefully as the request's own credentials. Printing a snapshot is safe:
`fmt` with any verb, `String`, and a `slog` attribute replace the
credential headers (`Authorization`, `Cookie`, `Proxy-Authorization`, and
any header named like `X-Api-Key` or `X-Auth-Token`), the bearer token, and
claims that hold it with `<redacted>`. Only JSON encoding keeps them, because a stored
snapshot needs them.
