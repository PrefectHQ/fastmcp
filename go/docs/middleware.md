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

## Differences from Python FastMCP

- The SDK refuses a request with an unknown method or params it cannot
  read before any middleware runs, so middleware never sees those.
  Python's `on_message` does.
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
