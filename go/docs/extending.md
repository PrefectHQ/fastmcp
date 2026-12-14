---
title: Extending
description: Add protocol extensions with their own methods and lifespan, serve components from providers, mount other servers, and run handlers after the request has ended.
---

Most servers need only [tools](tools.md), [resources](resources.md), and
[prompts](prompts.md). This page is for code that extends the server
itself: a protocol extension such as [background tasks](tasks.md), a source of
components that the server does not register one by one, another server
mounted on this one, or work that runs after the request that started it
has ended.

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

### Requests that stay open

A handler that holds its request open until the client goes away, such
as one that streams events, would keep `Shutdown` waiting until its
context ends. `fastmcp.Stopping(ctx)` returns a channel that is closed
when the server starts to shut down: when `Shutdown` begins, when `Run`
starts to stop its HTTP server or its stdio context ends, or when the
`http.Server` that serves `Handler` begins its `Shutdown`. Such a
handler selects on it and returns:

```go
func (w *watchExtension) wait(ctx context.Context, _ *watchParams) (*watchResult, error) {
	close(w.waiting)
	select {
	case <-fastmcp.Stopping(ctx):
		return &watchResult{Reason: "server stopping"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
```

### Request headers

A Streamable HTTP client copies what a request acts on into headers, so
that a proxy can route it without reading the body: the name into
`Mcp-Name`, and each argument the input schema marks with
`x-mcp-header` into an `Mcp-Param-*` header. go-sdk checks these for
`tools/call`. A custom method that names what it acts on calls
`fastmcp.CheckRequestHeaders` with the name, its input schema, and the
arguments. When a header does not match, it returns error -32020, which
the server answers with HTTP status 400, as Python FastMCP does. Over
stdio and in memory there are no headers, and it returns nil:

```go
deploy := fastmcp.CustomMethod("deploy/run", func(ctx context.Context, p *deployParams) (*deployResult, error) {
	// Over HTTP, a request whose Mcp-Name is not p.Name, or whose
	// Mcp-Param-Region does not mirror the region argument, fails
	// here with -32020 and status 400.
	if err := fastmcp.CheckRequestHeaders(ctx, p.Name, deploySchema, p.Arguments); err != nil {
		return nil, err
	}
	return &deployResult{Deployed: p.Name}, nil
})
```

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

Before it calls a provider's tool, the server checks the call as it
checks a call of its own tools: the arguments must satisfy the input
schema the provider lists for the tool, and over HTTP, each `Mcp-Param-*`
header must match the argument its `x-mcp-header` names. Arguments the
schema refuses are a tool error with the validator's message. A header
that does not match is the protocol's `HeaderMismatch` error, code -32020.
The arguments reach the provider as the client sent them, without the
schema's defaults filled in. A call of a tool the provider does not list,
or whose schema the server cannot read, is passed on unchecked, and for an
unreadable schema the server logs a warning. To find the tool, the server
lists the tools of each provider before the one that serves the call, once
per call, as Python FastMCP's `get_tool` does; a provider that lists over
the network makes that round trip for each call.

`fastmcp.NewProxyProvider` is a provider of another MCP server's
components; [Proxy](proxy.md) describes it.

`AddProvider` takes the same options as `Mount`, below:
`WithNamespace` and `WithToolNames`. `fastmcp.Namespace(prefix).Provider`
wraps a provider in a namespace without adding it:

```go
func ExampleProviderOption() {
	gateway := fastmcp.New("gateway")
	gateway.AddProvider(shoutProvider{}, fastmcp.WithNamespace("loud"))

	printTools(gateway)
	// Output: loud_shout
}
```

## Mounting servers

`Mount` serves another server's tools, resources, templates, prompts, and
skills through this one, as Python FastMCP's `mount` does. The mount is
live: a component added to the mounted server later is served at once,
and clients listening for list changes on the parent hear of it.
`WithNamespace` keeps the mounted server's names apart from the parent's:
in the namespace `weather`, the tool `forecast` is `weather_forecast` and
the resource `data://cities` is `data://weather/cities`.

```go
// newWeather returns a server with one tool, forecast, and one resource,
// data://cities.
func newWeather() *fastmcp.Server {
	weather := fastmcp.New("weather")
	fastmcp.AddTool(weather, "forecast", func(_ context.Context, a cityArg) (string, error) {
		return "Sunny in " + a.City, nil
	})
	fastmcp.AddResource(weather, "data://cities", func(context.Context) (string, error) {
		return "London, Paris", nil
	})
	return weather
}

func ExampleServer_Mount() {
	gateway := fastmcp.New("gateway")
	gateway.Mount(newWeather(), fastmcp.WithNamespace("weather"))

	ctx := context.Background()
	c, err := client.Connect(ctx, gateway.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	forecast, err := client.CallToolAs[string](ctx, c, "weather_forecast", cityArg{City: "London"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(forecast)
	cities, err := c.ReadResource(ctx, "data://weather/cities")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(cities.Contents[0].Text)
	_ = c.Close()
	// Output:
	// Sunny in London
	// London, Paris
}
```

A namespace prefixes tool and prompt names with the namespace and `_`, and
puts it first in the path of a resource or template URI. A URI without
`://`, such as `urn:example:config`, keeps its name. Resource links in a
mounted tool's result or prompt's messages are rewritten into the
namespace, so a client can read what they point at. Skills are served
under the namespace too: the mounted server's `skill://deploy/SKILL.md` is
`skill://weather/deploy/SKILL.md` on the parent.

Without a namespace, the mounted server's components keep their names, and
the parent's own components, and those of providers added before the
mount, win a name both serve. `WithToolNames` renames tools before the
namespace applies, and a renamed tool is no longer served under its old
name:

```go
func ExampleWithToolNames() {
	gateway := fastmcp.New("gateway")
	gateway.Mount(newWeather(),
		fastmcp.WithToolNames(map[string]string{"forecast": "outlook"}),
		fastmcp.WithNamespace("weather"))

	printTools(gateway)
	// Output: weather_outlook
}
```

A request for a mounted component runs the parent's middleware, then the
mounted server's middleware and tool call interceptors, then its handler.
The handler sees the client's request: its HTTP headers, its access
token, and its capabilities, so it can log to the client, report
progress, and ask for input with [elicitation](elicitation.md). A
`Timeout` on a mounted tool times the call out as it does on the mounted
server, with the same message and an error that matches `ErrToolTimeout`
in the parent's middleware. In-process calls such as `fastmcp.ReadResource`
from a mounted handler run through the mounted server's middleware and
routing, as a client request to it would, and return `ErrShutdown` only
once every server that started the mounted server has shut down. The
parent turns errors into what the client sees once, after its own
middleware. When the mounted server masks error details with
`WithMaskErrorDetails`, the errors the parent sends for it are masked
too, whether or not the parent masks its own. The message names the
component as the server masking the error sees it. If the child masks,
the error names `forecast`. If only the parent masks, it names
`weather_forecast`.

Skills come through the mounted server's middleware too: the parent asks
the mounted server's `skills/list`, so a middleware that refuses it, or
removes entries from it, hides those skills from the parent's
`skills/list`, `skills/get`, and `resources/directory/read`.

`Start` and `Shutdown` on the parent start and stop the mounted server's
extensions and providers. A server mounted on several parents, or also
started on its own with `Start` or `Run`, starts with the first of them to
start and stops with the last to stop. When the
mounted server serves skills, `Mount` registers the skills extension on
the parent, so it panics when the parent is already serving without that
extension, as `AddSkill` does. `Mount` panics when the mounted server is
the parent, or already serves the parent's components through its own
mounts, because a request would loop.

`fastmcp.Mounted(ctx)` reports whether a request is one that a parent
passed on to the mounted server, in the mounted server's middleware,
interceptors, and handlers. The client's request reached the parent, so
an extension uses it to tell the client's own call from one a parent
passed on, as the [tasks extension](tasks.md#mounted-servers) does.
`fastmcp.CalledInProcess(ctx)` reports whether a tools/call is one that a
handler made of its own server with `fastmcp.CallTool`, rather than one
the client sent, so an interceptor can act on the client's call only.

`s.MountedTool(ctx, name)` returns the server mounted on `s` that serves
the tool, and that server's name for it, or false for a tool `s` or one
of its own providers serves. `s.Extension(id)` returns the extension
registered on `s` under an identifier, so that an extension can ask a
mounted server's extension about a tool, as the tasks extension asks for
a mounted server's mode.

An extension that implements `fastmcp.ToolAdvertiser` adds fields to the
tools a client lists, after every middleware layer, which go-sdk's
`mcp.Tool` has no field for. The fields follow the tool's own in its
JSON. A field the tool already has, such as `name`, is left as it is, as
is a field an extension registered earlier added; an `AdvertiseTool` that
panics adds nothing. Each is logged.

`fastmcp.ToolProvider(ctx, name)` returns the provider that serves the
tool a tools/call for name runs, and the provider's own name for the
tool, through namespaces, renames, and mounted servers. It returns false
for a tool the server registered itself, for a name nobody serves, and
outside a request. An extension uses it to ask the provider about the
tool through an interface of the extension's own, as the tasks extension
asks a [`tasks.Forbidder`](tasks.md#providers-that-forbid-tasks). It
finds the tool the call reaches as the routing does: a tool the caller
may not see has no provider, and a mounted server's tool that stands in
for a disabled one is the one it follows.

A provider that wraps another, such as one that logs or caches the calls
it passes on, implements `fastmcp.ToolOwner` so that `ToolProvider`
looks through it to the provider it wraps. Without it, a wrapper around
a `fastmcp.ProxyProvider` lets the proxied tools run as tasks.

`fastmcp.CheckToolCallHeaders(ctx)` checks the Mcp-Param-* headers of the
tools/call in ctx against the tool the call reaches, as the server does
before the tool runs. An extension that answers a call in place of the
tool checks first, as the tasks extension does before it creates a task,
so a call the server refuses with HTTP 400 leaves nothing behind.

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
one notification. Adding a provider notifies for every list it changes.
A client hears of a change only when a list it may see changed; see
[Auth checks](auth-checks.md).

What a provider serves can change without the server hearing of it, such as
when the upstream server of a proxy adds a tool. The provider, or the code
that watches the upstream, calls `NotifyToolsChanged`,
`NotifyPromptsChanged`, or `NotifyResourcesChanged` on the server, as
Python FastMCP's `notify_tools_changed` and its siblings do, and they
reach every listening client, whatever it may see. The server makes the SDK send the notification by adding and removing a placeholder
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

## Knowing when what callers see has changed

`fastmcp.ChangeGeneration(ctx)` advances on component, provider, middleware,
transform, version filter, and visibility changes. The Notify methods advance
it too, including `NotifyResourceUpdated`. Mounted servers forward these
changes to their parents. A middleware can compare the generation between
requests to invalidate a result it computed.

The generation counts changes observed by this process. A caller's stored
visibility rules can expire or change on another replica. Direct changes
through `Server.MCP()` and external authorization decisions also leave the
generation unchanged.

```go
func (m *listMemo) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	generation := fastmcp.ChangeGeneration(ctx)
	if m.tools != nil && m.generation == generation {
		return m.tools, nil
	}
	tools, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	m.generation, m.tools = generation, tools
	m.lists++
	return tools, nil
}
```

## After the request

A handler normally reads its request from the context the server passes
it. Work that runs after the request has ended, such as a background task,
needs a copy. `fastmcp.Snapshot` takes one: the request's ID and method,
its `_meta`, its HTTP headers, the client's capabilities, and the access
token it was authenticated with, in a `RequestSnapshot` that marshals to
JSON. `fastmcp.Detach` serves a handler from a snapshot, and
sends what the handler logs and reports to a `RequestSink`. The detached
handler finds tools as they are when it runs, not as the request found
them:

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
snapshot too, and `Elicit` checks the snapshot's capabilities. The request
state that `Elicit` and `NeedInput` seal in a detached context lasts for
the sink's `StateTTL`, or the server's `WithStateTTL` when it is zero, so
a background task can wait for answers as long as it keeps the task. The
snapshot's headers and access token are credentials, so store it as
carefully as the request's own credentials. When you print a snapshot with
`fmt`, `String`, or `slog`, FastMCP replaces credential header values and
the bearer token with `<redacted>`. Header matching ignores case and treats
`_` as `-`. It covers names containing `api-key`, `apikey`, `subscription-key`,
`functions-key`, `dpop`, `token`, `secret`, `password`, `session`, `auth`,
`cookie`, or `credential`.

`fmt` and `String` omit claims whose names contain the bearer token and
redact scalar values whose printed form contains it. They also redact
values named `token`, `access_token`, `refresh_token`, `id_token`, or
`client_secret`, even inside arrays and objects. To bound work for cyclic
claims from custom verifiers, FastMCP copies at most 1,024 claim entries
for printing. It hides containers that exceed the remaining limit and
values outside the JSON types described by `VerifiedToken.Claims`.
`slog` omits claims entirely. JSON encoding for storage keeps the original
credentials.
