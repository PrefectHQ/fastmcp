# Middleware: the chain and its hooks

This note fixes the public names that middleware adds to fastmcp-go 0.2.0
and describes how the chain runs, so that auth checks (workstream 15),
telemetry (16), the built-in middleware (17), visibility (22), caching
(28), composition (14), and tasks (24) can build on it. The user guide is
[Middleware](../middleware.md). The seams it plugs into are in
[foundation.md](foundation.md).

## Public names

| Name | What it is |
| --- | --- |
| `Middleware` | Interface: `OnMessage`, `OnRequest`, `OnNotification`, `OnDiscover`, `OnCallTool`, `OnReadResource`, `OnGetPrompt`, `OnListTools`, `OnListResources`, `OnListResourceTemplates`, `OnListPrompts`, `OnComplete`, `CheckResourceAccess`. Python's `Middleware`. |
| `BaseMiddleware` | Embeddable defaults: every hook calls `next`; `CheckResourceAccess` allows. |
| `CallNext[Req, Res]` | `func(ctx, Req) (Res, error)`: the `next` of a typed hook. Python's `CallNext`. |
| `DiscoverRequest` | Alias of `mcp.ServerRequest[*mcp.DiscoverParams]`; the SDK names only the client's side. |
| `WithMiddleware(ms...)` | `ServerOption` that adds middleware in `New`, in order. |
| `Server.AddMiddleware(m)` | Adds one at the end of the chain, at any time. Panics on nil. |
| `LookupTool`, `LookupPrompt`, `LookupResource`, `LookupResourceTemplate` | `(ctx, name or uri) (component, bool)`: the component a request resolves to, anywhere in a request. Python's `get_tool` and its siblings. |

Signatures. The generic hooks take `(ctx, method string, req mcp.Request,
next mcp.MethodHandler)` and return `(mcp.Result, error)`, the shape of
go-sdk's own middleware. Each typed hook takes the SDK's typed request and
a `CallNext` and returns the SDK's typed result, except `OnCallTool`,
which returns `mcp.Result` so an extension's result, such as a
`CreateTaskResult`, passes through (Go critique R6). List hooks return the
SDK list result (`*mcp.ListToolsResult` and so on), not a slice as Python
returns a sequence, so a hook keeps `_meta` and the cache fields, and
`dispatch` can page what comes back.

## The chain

Each `AddMiddleware` appends one `dispatchWrapper` (`layer` in
`middleware.go`) to `Server.middleware`, the slot the foundation left, and
the value to `Server.middlewares`. `serveChain` builds the chain on every
request, first added outermost, around a terminal handler; `dispatch`
calls it with its routing as the terminal. The order is Python's and no
longer depends on go-sdk's `AddReceivingMiddleware`, which runs the last
added first. `Server.middlewares` exists so code can ask every middleware
something outside the chain (`middlewareList`, `checkResourceAccess`).

Within one layer the hooks nest as Python's `_dispatch_handler` nests
them: `OnMessage`, then `OnRequest` or `OnNotification` (a method that
starts with `notifications/`), then the typed hook, whose `next` is the
next layer. The typed hook is chosen by the Go type of the request the
generic hooks pass on, the way `route` chooses, not by the method string.
A request with no typed hook, such as a custom method, goes from
`OnRequest` straight to the next layer. `resources/read` runs
`CheckResourceAccess` before `OnReadResource`; a refusal skips the typed
hook and the rest of the chain. Python's default `on_read_resource` calls
`check_resource_access` itself; in Go the layer calls it, because an
embedded `BaseMiddleware` cannot call its outer type's method.

A typed hook's `next` checks that the rest of the chain returned the
hook's result type. Only a generic hook further in can return another
type, and the typed hook cannot pass it on, so that is a -32603 naming
both types. A typed hook that returns neither a result nor an error is a
-32603 too; without the check the SDK would send a null result. `page`
makes the same check for a nil list that a generic hook returns.

## The boundary

`dispatch` runs `serveChain`, and then `page` for a list, inside
`atBoundary` (`middleware_chain.go`), for every request, with or without
middleware. There:

- A panic anywhere inside, in a hook, a provider, a custom method, or
  paging, is recovered, logged with its stack, and treated as an error.
  go-sdk's goroutines do not recover, so one panic would end the process.
  Handlers of tools, resources, and prompts recover their own panics and
  return them as failures.
- `chainError` translates an error once, as Python's request handlers
  translate one:
  - An error that wraps a `*jsonrpc.Error` goes out as it is, unless a
    component handler failed with it. That keeps the SDK's own refusals,
    which it wraps with `%w` (a prompt's missing argument is -32602), and
    an error that middleware built for the client.
  - On `resources/read`, the SDK's resource-not-found error and an error
    that wraps `ErrNotFound` both become an invalid-params error with the
    requested URI in the message and `data.uri`.
  - On `tools/call`, a tool's failure, or any error that wraps `*Error`,
    becomes a tool error (`isError`), as Python returns a `ToolError` as
    an error result.
  - Anything else goes to the SDK, which sends -32603 with its message.
  - With `WithMaskErrorDetails`, `visible` shows only the `*Error` the
    error wraps. Without one, a component's failure shows Python's
    message naming the call (`Error calling tool 'x'`), anything else
    shows `Internal server error`, which Python's 2026-07-28 runner sends
    for an unexpected exception, and the server logs the error.

A component's failure is a `failure` (`errors.go`): `finish` wraps a
handler's error or panic in one, with the call it failed, in place of
masking it. Python raises `ToolError(...) from e` inside `call_next`, so
its middleware sees an exception whose `__cause__` is the original; in Go
every layer sees the failure as an error, and `errors.Is` and `errors.As`
reach what the handler returned. 17's `ErrorHandlingMiddleware`, logging,
and `RetryMiddleware` act on tool, resource, and prompt failures where
Python's do (`TestMiddlewareCanRetryAFailedTool`). Python masks inside
`call_tool`, before its middleware; Go masks after, so a middleware sees
the details that masking hides from the client. A middleware that sends
those details on, to a log or a span, decides for itself whether to.

A handler error that is a `*jsonrpc.Error`, not one that wraps it, and an
error wrapping a missing-capability `*jsonrpc.Error` are not failures:
`finish` returns them as they are, and they go out as protocol errors.

## Lists

`dispatch` strips the cursor, runs the chain, and pages the result, so a
list hook sees every component of the merged list and a filter never
leaves a page short (foundation, "Lists and pagination"). `page` sorts
and cuts a copy of the result and its items, and never writes to what the
chain returned, so a middleware may return the same list to every request
(28). An empty or nil list goes out as `[]`.

## Lookups

Python's middleware reads components through
`context.fastmcp_context.fastmcp.get_tool(name)`: 15 reads a tool's tags
and auth before a call, 16 names spans after the resolved component, 22
and 28 need the component's tags or version. go-sdk has no lookup, so a
lookup lists. `serveChain` puts the chain state in `ctx`: the server, the
terminal (the server's routing), and the request. `LookupTool` calls the
terminal directly with a synthetic `tools/list` request, so the list runs
no middleware, and finds the first item by key. The synthetic request
reuses the original request's session and headers, so a provider that
lists by caller sees the same caller.

Semantics and limits:

- Lookups work anywhere the request's `ctx` reaches: middleware hooks,
  tool, resource, and prompt handlers, interceptors, custom methods, and
  a context made with `Detach` from one of those. Outside a request they
  report false.
- A lookup returns the component as the server's registry and providers
  list it, before any middleware changes the list. A filter that lives in
  middleware does not hide a component from lookups. If 22's visibility
  must hide components from lookups, as Python's `get_tool` applies
  visibility, it belongs in the lister, not in middleware.
- `LookupResource` returns fixed resources only, by exact URI.
  `LookupResourceTemplate` matches the server's own templates first, in
  registration order, as `readResource` tries them, then every other
  listed template in list order; a template `parseTemplate` refuses
  matches nothing. `readResource` tries the SDK's templates before the
  providers', and a lookup does not tell those apart, so a URI that both
  an SDK template and a provider's template match may resolve to the
  provider's template in a lookup and to the SDK's in a read.
- Each lookup lists everything again: O(components) per call. Python's
  `get_tool` also asks every provider.
- A provider that looks up its own kind of component while it lists them
  would list again without end. A lookup inside the listing that a lookup
  of the same kind started finds nothing, and the server logs an error
  (`TestALookupInsideTheListItReadsFindsNothing`).

## Mount (workstream 14)

`serveChain(ctx, method, req, terminal)` runs a server's chain around any
terminal handler. 14 calls `child.serveChain` with a terminal that routes
to the child's own components, so the child's middleware runs on
delegated calls, as in Python. The child's chain state replaces the
parent's in `ctx` for the call, so lookups inside the child find the
child's components. `atBoundary` runs only in `dispatch`, so the child's
errors reach the parent's middleware untranslated, and the parent's
boundary translates them once. The request value in `ctx` is still the
parent's (`dispatch` installed it), so a child's context functions read
the parent's request; 14 decides whether the child needs its own.

## Task results (workstream 24)

Extensions' `tools/call` interceptors run inside `route`, after every
middleware (foundation). `OnCallTool`'s `next` returns whatever the
interceptors return, so a middleware sees a task's `CreateTaskResult` and
returns it unchanged (`TestATaskResultPassesThroughOnCallTool`). A
middleware that inspects results type-switches on `*mcp.CallToolResult`
and passes anything else through. 28 must not cache a task result.

An interceptor's `next` returns a tool's failure as an error too. A call
on a context from `Detach`, which an extension makes when it runs the
tool after the request has ended, has no boundary after it, so `callTool`
translates the error itself and returns the tool error, masked as the
server masks (`TestADetachedToolCallStillGetsAToolError`). 24's worker
then stores an `isError` result as Python stores a failed tool's result.

## Notes for the workstreams built on this

- **15, auth checks.** `AuthMiddleware` filters in the four list hooks,
  checks calls in `OnCallTool` with `LookupTool`, and puts the resource
  policy in `CheckResourceAccess`, which reads call through the layer and
  `s.checkResourceAccess` runs for code that must know without reading
  (Python's `_check_resource_access`, used by skills discovery).
  `_chain_shortfall` and `_listed_by_auth_middleware` walk
  `s.middlewareList()` with a type assertion to `AuthMiddleware`. Reading
  tags means reading `Meta["fastmcp"]["tags"]`, which is `[]string` for
  the server's own components and `[]any` for anything decoded from JSON
  (a proxy). This workstream adds no tags helper; it is left to 13
  (component metadata) or 15, which should read both forms. Python's
  `AuthMiddleware.on_request` empties completions for a denied reference;
  `OnComplete` serves that.
- **16, telemetry.** The otel middleware must be added first to wrap
  everything, since Python's server spans are not middleware and wrap all
  of it. The span name comes from the typed request (`tools/call {name}`)
  and component attributes from a lookup. Errors arrive untranslated and
  unmasked (the boundary is outside the whole chain), a tool's failure
  included, which is Python's `tool_error`; a span that records the
  message decides whether masking applies to it.
- **17, built-in middleware.** `ErrorHandlingMiddleware` and logging use
  `OnMessage`; rate limiting uses `OnRequest`; timing wraps `next`.
  `ResponseLimitingMiddleware` type-switches the `OnCallTool` result.
  `ToolInjectionMiddleware` appends in `OnListTools` and answers in
  `OnCallTool`; lookups do not see injected tools (Python's
  `_get_injected_tool` makes `get_tool` see them), so if 15 must
  authorize injected tools, the lookup consults `middlewareList` for an
  injecting interface.
- **22, visibility.** See the lookup note above.
- **28, caching.** Key on the typed params; do not cache a
  non-`*mcp.CallToolResult` result. A cached list may be returned as it
  is, since `page` copies it; a cached tool result is sent as it is, so
  return a copy if anything after the cache changes it.

## Differences from Python FastMCP

- The SDK refuses unknown methods and unreadable params before middleware
  runs; Python's root `on_message` pass observes them.
- No `MiddlewareContext`: the method and request are arguments, the
  request's details come from the context functions, and a hook changes
  the request by passing another to `next`. `source` is always the
  client, `type` follows from the hook, and `timestamp` is `time.Now()`.
- No `on_initialize`: the server speaks only 2026-07-28.
- `OnComplete` is new; Python sees completion only in `on_request`.
- List hooks return SDK list results, not sequences.
- A middleware returning `NeedInput` is not supported; only handlers ask
  for input.
- Masking happens after the middleware, not before it, so middleware sees
  a failure's own message (see "The boundary").
