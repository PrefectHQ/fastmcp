# Foundation: the seams later work builds on

This note fixes the public names that the foundation adds to fastmcp-go
0.2.0 and describes the internal seams that the middleware, list-changed,
completion, composition, tasks, and events work plug into. The user guide
for the public API is [Extending](../extending.md).

## Public names

| Name | What it is |
| --- | --- |
| `Extension` | Interface: `Identifier`, `Settings`, `Methods`, `InterceptToolCall`, `Start`, `Stop`. Python's `ServerExtension`. |
| `BaseExtension` | Embeddable defaults for every `Extension` method except `Identifier`. |
| `WithExtension(e)` | `ServerOption` that registers an extension in `New`. |
| `ToolCallHandler` | `func(ctx, *mcp.CallToolRequest) (mcp.Result, error)`: the continuation an interceptor calls. |
| `Method`, `CustomMethod[P, R](name, handler)` | A custom JSON-RPC method, installed with go-sdk's `AddReceivingCustomMethod`. The handler is `func(ctx, P) (R, error)`; the request is in `ctx`. |
| `Server.Start(ctx)`, `Server.Shutdown(ctx)` | Run the extensions' and then the providers' lifespans. `Run` calls both; `Handler` and `InMemory` users call them. |
| `Provider` | Interface: `ListTools`, `CallTool`, `ListResources`, `ListResourceTemplates`, `ReadResource`, `ListPrompts`, `GetPrompt`, `Start`, `Stop`. Calls return `(result, served bool, error)`. Python's `Provider`, whose `lifespan()` is `Start` and `Stop` here. |
| `BaseProvider` | Embeddable provider that serves nothing and has an empty lifespan. |
| `Server.AddProvider(p)` | Adds a provider at any time, serving or not. |
| `RequestSnapshot` | `ID`, `Header`, `ClientCapabilities`; marshals to JSON. |
| `RequestSink` | `Log slog.Handler`, `Progress func(ctx, progress, total, message)`. |
| `Snapshot(ctx)`, `Detach(ctx, snap, sink)` | Take a snapshot of the request in `ctx`; serve the context functions from one. |

Implementers embed `BaseExtension` and `BaseProvider`. The docs of
`Extension` and `Provider` say that later versions may add methods with
defaults on the base types, so adding one is not a breaking change for a
type that embeds its base.

There is no public `AddExtension`: an extension changes the capabilities,
which go-sdk reads without a lock, so extensions are fixed when serving
starts. `AddSkill` registers the skills extension internally, before
serving, as it registered the capability before.

## The request path

`New` installs exactly three go-sdk receiving middlewares, in this order:

```text
push.Scope  ->  running.track  ->  dispatch  ->  [middleware chain]  ->  route  ->  go-sdk handler
```

- `push.Scope` (`internal/push`) gives each call a pusher for the
  notifications go-sdk has no API for, such as `notifications/events/*`,
  and closes it when the call returns, before go-sdk writes the response.
  The package comment describes the mechanism and the go-sdk behavior it
  relies on.
- `running.track` counts handlers so `Run` and `Shutdown` wait for them.
- `dispatch` (`dispatch.go`) installs a request value in `ctx` for every
  method, so the context functions work in middleware, interceptors, and
  custom methods, not only in tools, resources, and prompts.
- The middleware chain is `Server.middleware`, a slice of
  `dispatchWrapper` (`func(mcp.MethodHandler) mcp.MethodHandler`), first
  added outermost, empty today. Middleware (workstream 6) appends with
  `s.addMiddleware` from its own file and exposes `WithMiddleware` through
  `serverConfig.setup`, which `New` runs after it builds the server, so
  neither needs `server.go` or `option.go`.
- For the four list methods, `dispatch` takes the cursor off the request
  before the chain runs, and pages the result after the chain returns
  (below), so middleware sees and edits the whole list.
- `route` sends the four list methods to the lister (below), `tools/call`
  through the extensions' interceptors to `callTool`, and `resources/read`
  and `prompts/get` to the server's own component or the providers.
  Everything else, custom methods and `completion/complete` included, goes
  to go-sdk.

go-sdk binds its terminal handler to the session's server
(`serverMethod` in go-sdk `shared.go:386-392`), so a `next` handler always
reaches the server that received the request. Mount (workstream 14) cannot
reach a child's own registry by passing the request through the parent's
`next`; it needs the child's `route` with a terminal of its own, or an
in-memory session to the child.

## Lists and pagination

go-sdk is built with `PageSize: 1 << 30`, so it returns its whole registry
in one page. The lister, at the end of the chain, returns the whole merged
list: the go-sdk result (after `advertiseTemplates` for templates), then
each provider's list in order; the first item of each key wins; the item
named `fastmcp.list-changed` is dropped; sorted by key. The middleware
chain sees that list, and `dispatch` pages what the chain returns, as
Python's `_apply_pagination` runs after its list middleware. A layer that
filters (auth, workstream 15; visibility, workstream 22) or injects
(workstream 17) therefore works on every component, and pages never come
back short with a `nextCursor`. `dispatch` sorts the list again, stably,
before it pages, because a layer may append out of order. A result of
another type, which a layer returned in place of the list, goes out
unpaged.

The page size is `WithPageSize`, or go-sdk's default when it is 0; `New`
panics on a negative size, as Python's constructor rejects
`list_page_size <= 0` and go-sdk's `NewServer` rejects a negative one.
The cursor is the unpadded base64url of the JSON string of the last key
of the previous page, the same scheme `skills/list` uses. Paging by key
means an item added between pages does not shift the next page; the JSON
encoding means an empty key, which only a provider can produce, still
makes a non-empty cursor. A cursor that does not decode is -32602. A
provider whose list fails is logged and left out, which is Python's
default `provider_error_strategy="warn"`.

The sentinel name is the one the list-changed work (workstream 7) adds and
removes to make go-sdk send `notifications/*/list_changed` through its own
listen handler; the filter is already in `merge`.

## Resolution of calls

Lists and calls use one order: the server's own components, including
any added directly through `Server.MCP()`, then the providers in the order
they were added. A list keeps the first item of each key, and a call goes
to the same component. go-sdk has no lookup method, so `tools/call` and
`prompts/get` ask go-sdk first and go to the providers only when go-sdk
answers with its own "unknown tool" or "unknown prompt" error (-32602 with
that exact message); a name nobody serves gets that error. Reads try the
server's fixed resource, then its templates in registration order, then
go-sdk (resources and templates added through `MCP()`), then the providers
when go-sdk answers "Resource not found" (-32602, per SEP-2164). If a go-sdk upgrade
changes those errors, no provider is reached and the provider tests fail.
go-sdk validates `Mcp-Param-*` headers and input schemas only for its own
tools, so a provider tool gets neither; composition (workstream 14) owns
adding that check for provider tools.

## The change bus

`changeBus` (`changes.go`) is unexported: every subscriber is in the root
package. A subscriber holds a pending bit set (`toolsChanged`,
`resourcesChanged`, `promptsChanged`) and a one-slot signal channel;
`publish` ORs the bits in and signals without blocking. A slow subscriber
reads one signal for many changes and their union, so it never lags and
never loses which lists stayed the same. Every `Add*` function, `AddSkill`,
and `unregister` publish after go-sdk has the change; `AddProvider`
publishes every list. Workstream 7 registers a synchronous listener
(`changeBus.listen`, not a subscriber) that makes go-sdk send list-changed
notifications; workstream 14 forwards a child's changes to its parent.

## Extensions

`WithExtension` panics in `New` on an empty or repeated identifier, a
method two extensions serve, or a method go-sdk refuses (a standard
method). The server reads an extension's `Identifier`, `Methods`, and
`Settings` once, before it takes its lock, and keeps the identifier, so
it never runs extension code under the lock. `AddSkill` panics when a
user extension already has the skills identifier, instead of leaving
skills unserved. Interceptors nest with the first registered outermost,
and run inside the middleware chain, as Python's run after its
middleware.

The lifespan covers extensions and providers. `Start` starts the
extensions in registration order and then the providers in the order they
were added, which is Python's order (`_extensions_lifespan`, then each
`provider.lifespan()`). When one fails, it stops those that started in
reverse and returns the error; a second `Start` is a no-op. A provider
added after `Start` is not started, as in Python. `Shutdown` waits for
running handlers, then stops in reverse order (providers, then
extensions) and joins the errors. When its ctx ends during the wait, it
stops waiting, stops everything anyway with that ctx, and returns
`ctx.Err()` joined with the stop errors, as `http.Server.Shutdown` gives up
on its connections. Start and Shutdown serialize on a one-slot channel, not
a mutex, so a `Start` called during a long `Shutdown` returns its own
ctx's error instead of blocking until the handlers return. `Run` calls
`Start` before serving (closing the listener or the stdio streams it was
handed when `Start` fails) and `Shutdown`, with a ctx that does not end,
after its own handler wait.

Task goroutines (workstream 24) are tracked by the tasks extension, not by
`running.track`: the extension counts them and cancels them in its own
`Stop`. `running.track` counts only request handlers. If tasks counted
their goroutines there, `Shutdown` would wait for goroutines that only
`Stop` can end, and `Stop` runs after the wait. This departs from plan
section 24, which put task goroutines in the handler count.

## Detached requests

The request value (`request.go`) reads its details through a
`requestSource`: `liveSource` wraps the go-sdk request and its session;
`detachedSource` wraps a `RequestSnapshot` and a `RequestSink`. `begin`
takes the source the dispatcher or `Detach` put in `ctx`, so a tool run
through a captured `ToolCallHandler` with a detached context logs to the
sink, reports progress to the sink, reads headers and the request ID from
the snapshot, and checks `Elicit` and `NeedInput` against the snapshot's
capabilities. Input legs need nothing more: the task layer sets
`InputResponses` and `RequestState` on a copy of the `tools/call` params
and calls the continuation again (see
`TestADetachedToolRunsInLegsFromASnapshot`).

The snapshot carries every header, credentials included, because a
detached handler's `AllHeaders` must match a live one's. A backend that
persists snapshots stores them as carefully as tokens.

## Completion

`completion/complete` is answered in `route` (`completion.go`), not by
go-sdk's `CompletionHandler`. go-sdk advertises `completions` whenever its
handler is set and reads the handler only when the server is built, so a
completer added later could not turn the capability on. The server sets
`caps.Completions` itself, when `WithCompletion` or the first `Complete`
option is given, and without it the request goes on to go-sdk, which
answers method not found. A reference to a prompt or template the server
does not serve is refused with -32602 before any handler runs. The request
runs through the middleware chain first.

## Modules

The root module holds the subpackages `auth`, `auth/ssrf`, `tasks`,
`events`, `store`, `store/storetest`, `store/file`, and `store/encrypted`.
`oauth` (with `oauth/providers`), `otel`, `openapi`, and `store/redis` are
nested modules with a committed `replace` of the root. The store packages
(`store`, `store/storetest`, `store/file`, `store/encrypted`, and the
`store/redis` module) hold code, described in `docs/storage.md`; the
others are each a `doc.go` today. `store/redis` requires the root at the
placeholder version `v0.0.0-00010101000000-000000000000` until the root is
tagged, so `make build-pinned` skips it. The
Makefile's `MODULES` list drives every target with `GOWORK=off`; a module
with no statements passes the coverage gate as "0 of 0". `make
modules-check`, which `make check` and CI run, fails when `MODULES` does
not list exactly the directories with a `go.mod`, `tools/` aside, so a new
nested module cannot be skipped by every target.
