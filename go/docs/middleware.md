---
title: Middleware
description: Run code around every request the server receives, to log, time, authorize, filter lists, or answer a request itself.
---

Middleware runs around every request and notification a server receives,
before the server routes it to a tool, resource, or prompt and after the
result comes back. Use it for work that applies to many components at
once: logging, timing, authorization, hiding components from lists, or
answering some requests without running the handler. It is the Go form of
Python FastMCP's `Middleware`, with the same hooks and the same order.
For authorization by scope, role, or tag, use the built-in
`fastmcp.NewAuthMiddleware`, which [Auth checks](auth-checks.md)
describes.

## Writing middleware

A middleware is a type that implements `fastmcp.Middleware`. Embed
`fastmcp.BaseMiddleware`, which gives every hook a default that calls
`next`, and override only the hooks you need. Later versions may add
hooks to `Middleware`, with defaults on `BaseMiddleware`, so a middleware
that embeds it keeps compiling. This one prints each request before and
after the server handles it:

```go
// requestLogger prints each request before and after the server handles
// it. It skips server/discover, which every client sends on connecting.
type requestLogger struct {
	fastmcp.BaseMiddleware
}

func (requestLogger) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "server/discover" {
		return next(ctx, method, req)
	}
	fmt.Println("->", method)
	res, err := next(ctx, method, req)
	fmt.Println("<-", method, err)
	return res, err
}
```

Add it with `fastmcp.WithMiddleware` in `New`:

```go
s := fastmcp.New("logged", fastmcp.WithMiddleware(requestLogger{}))
fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })
```

`s.AddMiddleware(m)` adds one later, even while the server is serving; a
request that has started keeps the chain it started with.

A hook gets the request and `next`, which runs the rest of the chain. It
may change the request before it calls `next`, change or replace what
`next` returns, return an error, or answer without calling `next` at all.
The context functions, such as `fastmcp.Headers`, `fastmcp.Logger`, and
`fastmcp.AccessToken`, work in every hook.

## Hooks

| Hook | Runs for | Result |
| --- | --- | --- |
| `OnMessage` | every request and notification | `mcp.Result` |
| `OnRequest` | every request, custom methods included | `mcp.Result` |
| `OnNotification` | every notification from the client | none (nil) |
| `OnDiscover` | `server/discover` | `*mcp.DiscoverResult` |
| `OnCallTool` | `tools/call` | `mcp.Result` |
| `OnReadResource` | `resources/read` | `*mcp.ReadResourceResult` |
| `OnGetPrompt` | `prompts/get` | `*mcp.GetPromptResult` |
| `OnListTools` | `tools/list` | `*mcp.ListToolsResult` |
| `OnListResources` | `resources/list` | `*mcp.ListResourcesResult` |
| `OnListResourceTemplates` | `resources/templates/list` | `*mcp.ListResourceTemplatesResult` |
| `OnListPrompts` | `prompts/list` | `*mcp.ListPromptsResult` |
| `OnComplete` | `completion/complete` | `*mcp.CompleteResult` |
| `CheckResourceAccess` | before `OnReadResource` | an error to refuse the read |

`OnMessage`, `OnRequest`, and `OnNotification` get the JSON-RPC method
and the SDK's request value, and `next` is an `mcp.MethodHandler`. The
other hooks get the SDK's typed request, such as `*mcp.CallToolRequest`,
and `next` is a `fastmcp.CallNext` that returns the typed result.

`OnCallTool` returns an `mcp.Result` rather than an `*mcp.CallToolResult`,
because an extension can answer a tool call with a result of its own,
such as a background task's. Check the type before you read the result.

`CheckResourceAccess` holds a read policy in one place: the server calls
it before `OnReadResource`, and wherever else it needs to know whether a
read would be allowed without reading.

Over HTTP, `OnNotification` runs for each notification a client POSTs once
the endpoint has checked the request's `Host`, `Origin`, and bearer token
and has sent 202 Accepted, so a slow hook does not hold the client. The
context functions work there as in a request, so `fastmcp.Headers` and
`fastmcp.AccessToken` read the POST's headers and token, and the hook's
context ends if the client closes the connection. The client has its 202
by then, so an error a hook returns reaches only the server's log. A
message with `"id": null` is a notification, as go-sdk reads it. The notifications a client can send
are `notifications/cancelled`, `notifications/progress`,
`notifications/initialized`, and `notifications/roots/list_changed`.

## Order

For one request, each middleware's hooks run from the most general to the
most specific: `OnMessage`, then `OnRequest` or `OnNotification`, then the
hook for the method. The typed hook's `next` runs the next middleware's
`OnMessage`. The middleware added first runs first, so it sees the
request before any other middleware and the result after all of them:

```go
// named prints its name when a tool call reaches it and when the result
// comes back.
type named struct {
	fastmcp.BaseMiddleware
	name string
}

func (m named) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	fmt.Println(m.name, "in")
	res, err := next(ctx, req)
	fmt.Println(m.name, "out")
	return res, err
}
```

```go
s := fastmcp.New("layered", fastmcp.WithMiddleware(named{name: "first"}, named{name: "second"}))
fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) {
	fmt.Println("tool")
	return "pong", nil
})
```

A call to `ping` prints `first in`, `second in`, `tool`, `second out`,
`first out`. Extensions that intercept `tools/call`
([Extending](extending.md)) run after all the middleware, just before the
tool.

## Answering a request

A hook that returns without calling `next` answers the request itself;
the middleware after it and the handler do not run:

```go
// maintenance answers every tool call itself, without running the tool.
type maintenance struct {
	fastmcp.BaseMiddleware
}

func (maintenance) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("down for maintenance")}}, nil
}
```

## Lists

A list hook sees the whole list, every component on every page, and the
server pages the list the chain returns. A middleware that filters a list
therefore never leaves a page short. This one hides tools tagged
`internal`:

```go
// hideInternal hides tools tagged "internal" from tools/list.
type hideInternal struct {
	fastmcp.BaseMiddleware
}

func (hideInternal) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Tools = slices.DeleteFunc(res.Tools, func(t *mcp.Tool) bool {
		fastmcpMeta, _ := t.Meta["fastmcp"].(map[string]any)
		tags, _ := fastmcpMeta["tags"].([]string)
		return slices.Contains(tags, "internal")
	})
	return res, nil
}
```

Hiding a tool from the list does not stop a client that knows its name
from calling it; refuse the call in `OnCallTool` too.

The server sorts and pages a copy of the list it gets back, so a
middleware that keeps a list to return again, as a cache does, can return
the same one each time. An empty list goes out as an empty array.

## Looking up components

`fastmcp.LookupTool`, `LookupPrompt`, `LookupResource`, and
`LookupResourceTemplate` return the component a request resolves to,
from the server's own registry and its providers, with its tags in
`_meta.fastmcp.tags`. Read tags with `fastmcp.ComponentTags` or
`fastmcp.HasTag`, not with a type assertion: the tags of the server's own
components are a `[]string`, and those of a component that went through
JSON, such as one a proxy fetched, are a `[]any`. The helpers read both.
They are Python's `get_tool` and its siblings. They
list the components again without running any middleware, and work
anywhere in a request: in a middleware hook, a handler, an extension's
interceptor, or a custom method. This middleware refuses calls to tools
tagged `admin`:

```go
// refuseAdmin refuses calls to tools tagged "admin". An *fastmcp.Error
// from OnCallTool reaches the client as a tool error.
type refuseAdmin struct {
	fastmcp.BaseMiddleware
}

func (refuseAdmin) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	tool, ok := fastmcp.LookupTool(ctx, req.Params.Name)
	if ok {
		fastmcpMeta, _ := tool.Meta["fastmcp"].(map[string]any)
		if tags, _ := fastmcpMeta["tags"].([]string); slices.Contains(tags, "admin") {
			return nil, fastmcp.Errorf("%s is for administrators", req.Params.Name)
		}
	}
	return next(ctx, req)
}
```

## Errors

Every middleware sees the errors of the middleware after it as errors,
and a tool, resource, or prompt that fails or panics is an error too, so
a middleware that logs or retries can act on it. `errors.Is` and
`errors.As` reach the error the handler returned. This middleware retries
a tool whose backend was restarting:

```go
// errUnavailable is the error the inventory tool fails with while its
// backend restarts.
var errUnavailable = errors.New("inventory backend unavailable")

// retryUnavailable calls a tool a second time when it failed with
// errUnavailable. It sees the tool's own error, before the server masks it.
type retryUnavailable struct {
	fastmcp.BaseMiddleware
}

func (retryUnavailable) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	if errors.Is(err, errUnavailable) {
		return next(ctx, req)
	}
	return res, err
}
```

When an error leaves the chain, the client gets what Python FastMCP sends
for it. The same rules apply to errors from providers and custom methods,
with or without middleware:

| Error | The client gets |
| --- | --- |
| an error that wraps a `*jsonrpc.Error`, unless a handler failed with it | that JSON-RPC error |
| on `resources/read`, an error that wraps `fastmcp.ErrNotFound` | the protocol's resource-not-found error, -32602 |
| on `tools/call`, a tool's failure, or an error that wraps a `*fastmcp.Error` | a tool error (`isError`) with its message |
| anything else | a JSON-RPC error, -32603, with the error's message |

With `fastmcp.WithMaskErrorDetails`, the server masks the message once,
after every middleware has seen the error. An error that wraps a
`*fastmcp.Error` shows only that error's message. A failed tool, resource,
or prompt shows a message that names it, such as `Error calling tool
'stock'`, and any other error shows `Internal server error`; the server
logs the original. Middleware sees the unmasked error, so a middleware
that sends it elsewhere, such as to a log, decides whether to hide its
details. A panic in a hook, a provider, or a custom method is an error
like any other, and the server logs its stack.

A typed hook that returns neither a result nor an error, or a generic hook
that returns the wrong result type for a method whose earlier middleware
has a typed hook, is an internal error.

## Built-in middleware

The `middleware` package holds the middleware that Python FastMCP ships,
with the same behavior. Each is built with a `New...` function that takes
an options struct, where the zero value is Python's defaults; an option
that is invalid panics when you build it, as `fastmcp.AddTool` does.

| Middleware | What it does |
| --- | --- |
| `LoggingMiddleware`, `StructuredLoggingMiddleware` | Log each message's start and its success or error, as `key=value` text or as JSON. |
| `TimingMiddleware`, `DetailedTimingMiddleware` | Log how long each request, or each tool call, resource read, prompt get, and list, takes. |
| `ErrorHandlingMiddleware` | Log and count errors, and turn them into JSON-RPC errors with Python's codes. |
| `RetryMiddleware` | Run a failed request again with exponential backoff. |
| `RateLimitingMiddleware`, `SlidingWindowRateLimitingMiddleware` | Refuse requests over a token-bucket or sliding-window limit, per client or globally. |
| `ResponseCachingMiddleware` | Answer repeated tool calls, resource reads, prompt gets, and lists from a store, for each caller, until a TTL ends or what callers see changes. |
| `ResponseLimitingMiddleware` | Cut a tool result over a size limit down to one text block. |
| `ToolInjectionMiddleware` | List and call tools that no component of the server provides. |
| `ToolTimeoutMiddleware` | End a tool call that runs past its timeout. |
| `DereferenceRefsMiddleware` | Inline `$ref` in the schemas of listed tools, for clients that do not follow references. |
| `UsageMiddleware` | Report each tool call and prompt get to a recorder. |

Add them like any middleware, and mind the order: the first added sees a
request first and its result last. Put `UsageMiddleware`, logging, and
timing first, so they see what the client gets, and `RetryMiddleware`
outside whatever it should retry.

### Errors and masking

Go middleware sees an error before `WithMaskErrorDetails` masks it, where
Python masks first. A tool that fails with `lookup db.internal:5432:
connection refused` reaches every middleware with that text, and a server
that masks hides it from the client afterward. So the built-in middleware
ask `fastmcp.MasksErrorDetails(ctx)` whether the server masks. When it does
not, they write the full text of an error, to a log or in an error they
build for the client, because the client sees that text anyway. When it
does, they write an error's text only when the client could see it
anyway: the message of a `*fastmcp.Error`, of a JSON-RPC error that a
handler or middleware returned, or of a `*middleware.RateLimitError`. For
any other error they write its type, such as `(*net.OpError; details
hidden)`, and the server logs the original.

Set `ErrorDetails` in the options of a middleware that has it, to write the
full text of every error even when the server masks. Do that when the log
is private to you. `ErrorHandlingMiddleware` also puts the text in the
JSON-RPC error it sends to the client with `ErrorDetails`, which defeats
the masking for the errors it transforms, so leave it off on a server that
masks.

### Logging

`LoggingMiddleware` logs each message twice, once when it arrives and once
with the outcome and duration, to the `slog.Logger` in `Logger` or to
`slog.Default()`. The payload options add the request's params to the first
message; the logs hold what clients send, so turn them on only where that
is fine.

```go
s := fastmcp.New("logged", fastmcp.WithMiddleware(
	middleware.NewLoggingMiddleware(middleware.LoggingOptions{Methods: []string{"tools/call"}}),
))
fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })
```

A call to `echo` logs:

```text
event=request_start method=tools/call source=client
event=request_success method=tools/call source=client duration_ms=0.05
```

`StructuredLoggingMiddleware` logs the same fields as one JSON object per
message, for log systems that parse a line, with no limit on the payload's
length unless you set `MaxPayloadLength`. Python's loggers have names such
as `fastmcp.middleware.logging`; give the middleware a `Logger` with the
attributes you want in their place.

### Timing

`TimingMiddleware` logs `Request tools/call completed in 1.23ms` for each
request, or `failed after 1.23ms: ...`. `DetailedTimingMiddleware` names
what it timed instead, as in `Tool 'echo' completed in 1.23ms`.

```go
s := fastmcp.New("timed", fastmcp.WithMiddleware(middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})))
fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })
```

### Error handling and retries

`ErrorHandlingMiddleware` logs every error, counts it for `ErrorStats`
(at most 1000 distinct `type:method` keys, then `<other>`), calls
`Callback` with the original error, and turns the error into a JSON-RPC
error unless it already wraps one: `Invalid params` (-32602) for bad JSON,
`Not found` (-32001) or the protocol's resource-not-found error for
`fastmcp.ErrNotFound` and `fs.ErrNotExist`, `Permission denied` and
`Request timeout` (-32000), and `Internal error` (-32603) for the rest.
A tool that fails reaches the middleware as an error, so it goes to the
client as a protocol error, not a tool result with `isError`; Python does
the same. Set `KeepErrors` to log and count without changing anything.

```go
s := fastmcp.New("handled", fastmcp.WithMiddleware(
	middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{}),
))
fastmcp.AddTool(s, "lookup", func(context.Context, struct{}) (string, error) {
	return "", fmt.Errorf("lookup: %w", fs.ErrPermission)
})
```

`RetryMiddleware` runs a request again, up to `MaxRetries` times (3), after
`BaseDelay` (1 second) times `BackoffMultiplier` (2) for each retry, at most
`MaxDelay` (60 seconds). It retries what `Retry` accepts, which is
`middleware.IsTransient` by default: an expired deadline, a network
timeout, a dropped or refused connection. A certificate failure, an
unsupported URL scheme, and a redirect loop are not transient. It does not retry once the request's own
context has ended. Python's default is `ConnectionError` and
`TimeoutError`.

```go
attempts := 0
s := fastmcp.New("retried", fastmcp.WithMiddleware(
	middleware.NewRetryMiddleware(middleware.RetryOptions{BaseDelay: time.Millisecond}),
))
fastmcp.AddTool(s, "fetch", func(context.Context, struct{}) (string, error) {
	attempts++
	if attempts == 1 {
		return "", fmt.Errorf("fetch: %w", &net.DNSError{IsTimeout: true})
	}
	return "fetched", nil
})
```

### Rate limiting

`RateLimitingMiddleware` keeps a token bucket for each client: up to
`Burst` requests at once (twice `RequestsPerSecond` by default), refilling
at `RequestsPerSecond` (10 by default). `SlidingWindowRateLimitingMiddleware`
admits `MaxRequests` in any `Window` (one minute by default), and tracks the
time of each request. A request over the limit gets a `*RateLimitError`,
which the client sees as JSON-RPC error -32000 with a message such as
`Rate limit exceeded for client: ann`. Every request counts, including
the `server/discover` that each client sends first.

```go
s := fastmcp.New("limited", fastmcp.WithMiddleware(
	middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{
		RequestsPerSecond: 5,
		Burst:             10,
	}),
))
```

Without a `ClientID` function, every request shares one bucket. `ClientID`
returns the key for a request, such as the client of the request's token:

```go
var byClient middleware.ClientID = func(ctx context.Context, _ string, _ mcp.Request) string {
	if token, ok := fastmcp.AccessToken(ctx); ok {
		return token.ClientID
	}
	return "anonymous"
}
```

Pass it as `RateLimitingOptions.ClientID` or
`SlidingWindowRateLimitingOptions.ClientID`.

The middleware forgets a client once its bucket would be full again, so
many short-lived clients do not use memory forever. `Global` applies one
bucket to everything and ignores `ClientID`. Python's rate limiters count in
one process only, and so do these.

```go
s := fastmcp.New("limited", fastmcp.WithMiddleware(
	middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{
		MaxRequests: 100,
		Window:      time.Minute,
	}),
))
```

### Response caching

`ResponseCachingMiddleware` answers a repeated `tools/call`,
`resources/read`, `prompts/get`, `tools/list`, `resources/list`, or
`prompts/list` from a `store.Store` until its TTL ends: 5 minutes for
lists, 1 hour for the rest, as in Python. The zero value of
`ResponseCachingOptions` is those defaults and a new in-memory store.

```go
s := fastmcp.New("cached", fastmcp.WithMiddleware(
	middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
		CallTool: middleware.CallToolCacheSettings{
			CacheSettings: middleware.CacheSettings{TTL: 10 * time.Minute},
			ExcludedTools: []string{"clock"},
		},
	}),
))
```

Each server instance has its own cache keys, including after a restart
with a persistent store. A key includes the verified token with its identity,
scopes, and claims. A token whose claims cannot be encoded as JSON bypasses
the cache. Tokenless callers share entries only within the same transport.
The version selector, arguments, and client support for tasks also distinguish
requests. Tool argument keys are sorted unless an object contains duplicate
names or case aliases whose order can change the decoded input. Use
`Partition` for results that also depend on a tenant header or other state.
A tool cache hit still checks the request's `Mcp-Param-*` headers.

A change to the server's middleware, registered components, visibility,
transforms, or version filters invalidates earlier entries. So do the Notify
methods, including `NotifyResourceUpdated`. Requests with active caller
visibility rules bypass the cache because rules can expire or change on
another replica. A server with mounted children bypasses its own cache so
each child's policy runs. Install a cache on the child to cache its responses.
Calling `Server.MCP()` bypasses caching on that server because the SDK
registry can change directly. A request that consults a proxy backend also
bypasses storage. The backend controls its registry and may authorize
different callers using headers forwarded by the proxy.

A response is stored only when the request completes without an error,
client input, an authorization check, or a provider failure that omitted
items from a list. This also applies when a tool calls another guarded tool.
Input continuations, tool results with `isError`, and background task
results bypass storage. The default `Live` predicate bypasses reads of
`skill://` resources, including namespaced skills. Supply another predicate
to choose which resources are always read. A tool that reads a live resource
also bypasses storage.

`MaxItemSize` defaults to 1 MiB and `MaxEntries` to 10,000 across methods.
Values at or below zero select these defaults. On a full cache, the oldest
write is evicted before a new key is stored. A failed eviction or write
returns the handler's response. A failed read runs the request normally. A stored response with a different
request key, method, or result type counts as a miss.
`Statistics` counts hits, misses, and writes per method. A hit returns a
decoded copy and skips middleware later in the chain. Put checks that must
run for every request before the cache.

Python uses the same six methods and default TTLs. Go also bounds the
entry count, invalidates on local server changes, and distinguishes server
instances and tokenless transports. Go's cache also handles mounted
servers, skill files, and failed store operations as described above.

```go
cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
	Store:       store.NewMemory(),
	MaxEntries:  1000,
	MaxItemSize: 64 << 10,
	Partition: func(ctx context.Context) string {
		return fastmcp.Headers(ctx).Get("X-Tenant")
	},
	Live: func(uri string) bool { return uri == "data://clock" },
})
```

### Response size limits

`ResponseLimitingMiddleware` measures each tool result as the JSON the
server sends. A result over `MaxSize` (1,000,000 bytes) becomes one text
block: the text blocks joined with a blank line, or the result's JSON when
it has none, cut to the longest prefix that fits with `TruncationSuffix`
added. The result keeps its `_meta` and `isError`; its structured content
is dropped, so the middleware also removes the output schema of the tools
it limits from `tools/list`. `Tools` limits only the tools it names.

```go
s := fastmcp.New("limited", fastmcp.WithMiddleware(
	middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{MaxSize: 200}),
))
fastmcp.AddTool(s, "dump", func(context.Context, struct{}) (string, error) {
	return strings.Repeat("log line\n", 100), nil
})
```

### Tool injection

`ToolInjectionMiddleware` adds tools to `tools/list` and answers calls to
them, for tools that a library supplies without owning the server.
`NewInjectedTool` builds one from a typed function, with the input schema
from the struct as `fastmcp.AddTool` does it. An injected tool replaces a
registered tool of the same name, and the middleware added first wins when
two inject one name. It answers without calling `next`, so the server's
extensions and its masking of handler errors do not apply to it, and
`fastmcp.LookupTool` does not find it; `ToolInjectionMiddleware.Tool` does.

`ToolInjectionMiddleware` is a `fastmcp.ToolInjector`, so authorization
applies to the tools it serves wherever `fastmcp.AuthMiddleware` sits in
the chain. Set `InjectedTool.Auth` to give a tool its own checks, as
`fastmcp.RequireScopes` does for a registered tool. A caller those checks
deny does not see the tool in `tools/list`, and a call to its name goes on
to the server as if the middleware did not serve it, so a registered tool of
that name stays. A caller that `AuthMiddleware` refuses gets the refusal,
and the tool is not listed.

```go
type greeting struct {
	Name string `json:"name" jsonschema:"who to greet"`
}

// greet is a tool that no component of the server provides.
var greet = middleware.NewInjectedTool("greet", "Says hello.", func(_ context.Context, in greeting) (*fastmcp.ToolResult, error) {
	return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("hello " + in.Name)}}, nil
})
```

```go
s := fastmcp.New("injected", fastmcp.WithMiddleware(middleware.NewToolInjectionMiddleware(greet)))
```

### Tool timeouts

`ToolTimeoutMiddleware` gives each tool a deadline, from `Default` or from
`Tools` by name. It runs the same code as the `Timeout` tool option, so the
two behave alike. When the time passes, the tool's context is cancelled and
the client gets a tool error, `Tool 'slow' execution timed out after 0.01s`,
at once. Middleware sees an error that matches `fastmcp.ErrToolTimeout` and
not `context.DeadlineExceeded`, so `RetryMiddleware` does not run the tool
again. Go cannot stop a goroutine that ignores its context, so such a tool
keeps running until it returns, and the server discards its result and its
progress and log records. This is the middleware form of Python's per-tool
`timeout`. To give one tool a
timeout when you register it, use the `Timeout` tool option, which is the
equivalent of Python's `timeout` argument; use this middleware to set a
default for every tool, or to set timeouts from outside the code that
registers the tools.

```go
s := fastmcp.New("timed", fastmcp.WithMiddleware(
	middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{
		Tools: map[string]time.Duration{"slow": 10 * time.Millisecond},
	}),
))
fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
})
```

### Inlining schema references

Some clients, such as VS Code Copilot, do not follow `$ref` in a tool's
schema. `DereferenceRefsMiddleware` replaces each local `$ref` in the input
and output schema of every tool in `tools/list` with a copy of its target,
and removes the `$defs`. Keywords beside the reference, such as
`description` and `default`, win over the target's. A `$ref` that does not
start with `#` is removed, so a schema from an untrusted server cannot make
anything fetch a URL. A schema that refers to itself, or would grow past
100,000 nodes, 128 levels, or 5 million characters, keeps its `$defs` and
has only its root `$ref` resolved. The middleware copies what it changes,
so a list shared between requests stays as it was, and remembers the result
for each distinct schema (up to 1,024), so a schema that is slow to inline
is inlined once. Python adds this
middleware to every server by default; here you add it yourself.

```go
m := middleware.NewDereferenceRefsMiddleware()
schema := map[string]any{
	"$defs":      map[string]any{"Color": map[string]any{"type": "string", "enum": []any{"red", "blue"}}},
	"properties": map[string]any{"color": map[string]any{"$ref": "#/$defs/Color", "default": "red"}},
}
listed := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "paint", InputSchema: schema}}}
```

### Usage metrics

`UsageMiddleware` hands a `middleware.Usage` to your `UsageRecorder` for
every tool call and prompt get: the method, the name (empty when the server
has no such tool or prompt), the duration, the error type and JSON-RPC
status code when it failed, and the authenticated user. The fields carry the
names of the OpenTelemetry MCP conventions, so a recorder can write them to
the `mcp.server.operation.duration` histogram that Python records.

The user is reported as a keyed hash by default, so usage can be grouped by
user without exporting who they are. The hash needs a secret in
`UserIDSalt`; `UserIDRaw` reports the identity as it is and `UserIDOmit`
reports none.

```go
type usageCounter struct{ count int }

func (c *usageCounter) RecordUsage(context.Context, middleware.Usage) { c.count++ }
```

```go
s := fastmcp.New("metered", fastmcp.WithMiddleware(
	middleware.NewUsageMiddleware(middleware.UsageOptions{
		Recorder:   printUsage,
		UserIDSalt: []byte("a-secret-value"),
	}),
))
```

## Differences from Python FastMCP

- The SDK refuses a request with an unknown method or params it cannot
  read before any middleware runs, so middleware never sees those.
  Python's `on_message` does. Over HTTP that includes a custom
  notification, which the endpoint answers with 400 Bad Request.
- There is no `MiddlewareContext`. The method and request are arguments,
  the request's details come from the context functions, and a hook
  changes the request by passing another one to `next`.
- `on_initialize` has no Go hook: the server speaks only 2026-07-28, which
  has no `initialize`.
- `OnComplete` has no Python counterpart; Python's middleware sees
  `completion/complete` only in `on_request`.
- A list hook returns the SDK's list result, such as
  `*mcp.ListToolsResult`, not a sequence of components.
- Python masks a failed tool's message before its middleware sees it, and
  keeps the original as the exception's cause. Go masks after the
  middleware, so the middleware sees the original message.
- Python's `PingMiddleware` has no Go counterpart: a 2026-07-28
  connection has no channel for the server to send a ping.
- Python adds `DereferenceRefsMiddleware` to every server; Go does not.
  Resource templates and prompts have no schema in Go, so it changes only
  tools.
