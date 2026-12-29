# Middleware

This note describes how `fastmcp::middleware` runs, where it sits in
`Handler::dispatch`, and where it differs from Python FastMCP's
`fastmcp.server.middleware`.  The user page is
[docs/middleware.md](../middleware.md).

## Public names

| Name | What it is |
| --- | --- |
| `trait Middleware` | Every hook, each with a default that calls `next`.  Hooks are declared as `fn ... -> impl Future + Send` and implemented with `async fn`. |
| `FastMCP::middleware(m)` | Adds a middleware.  It works before and while the server serves; the next request sees it. |
| `Message` | What the generic hooks see: the method, the `Context` (`None` for a notification), and the params as JSON.  It is `Clone`, so a hook can pass it on more than once. |
| `MessageNext::run(message)` | The rest of the chain for a generic hook. |
| `Reply` | The opaque answer a generic hook gets from `next` and returns. |
| `Next<P, R>::run(params, ctx)` | The rest of the chain for a typed hook.  `P` is `()` for a request with no params. |
| `RequestError` | The error every hook returns.  It keeps its cause. |
| `RequestError::into_tool_response(&ctx)` | The `tools/call` response the server would send for the error, masked as the server of `ctx` masks it. |
| `From<RequestError>` for `ToolError`, `PromptError`, `ResourceError` | A handler that calls `ServerHandle::call_tool` passes on its failure with `?`. |
| `ServerHandle::get_tool`, `get_resource`, `get_resource_template`, `get_prompt` | Lookups of one definition, with no middleware. |

The hooks and the requests they run for:

| Hook | Runs for |
| --- | --- |
| `on_message` | Every request, and every notification over stdio. |
| `on_request` | Every request. |
| `on_notification` | Every notification over stdio. |
| `on_discover` | `server/discover` |
| `on_call_tool` | `tools/call` |
| `check_resource_access`, then `on_read_resource` | `resources/read` |
| `on_get_prompt` | `prompts/get` |
| `on_complete` | `completion/complete` |
| `on_list_tools`, `on_list_resources`, `on_list_resource_templates`, `on_list_prompts` | The four lists. |

An extension method (`tasks/*`, `skills/*`, and any custom method) runs
`on_message` and `on_request` only.

## The chain

`middleware::run(server, operation, ctx)` reads the stack once, out of the
registry lock, and calls the first middleware.  Each middleware runs
`on_message`, whose `next` runs its `on_request`, whose `next` runs its
typed hook, whose `next` runs the next middleware's `on_message`.  After
the last middleware, `next` calls the operation's terminal function,
`Operation::answer`.  The first middleware added is the outermost, as in
Python.

Each request type implements `Hooked` (in `middleware/hooks.rs`), which
names its params type, how to rebuild the operation from params, which
typed hook it runs, and how its error reaches the client.

A generic hook sees the params as a `Box<dyn Params>`, so it can read them
as JSON but cannot change their type.  The typed layer downcasts the box
back to the request's params.  A hook that passes on a `Message` it kept
from another request, or returns a `Reply` from another request, fails the
request with an internal error ("a middleware passed on a message or a
reply of another kind of request") rather than panicking.

The stack is an `Arc<[Entry]>` that `FastMCP::middleware` replaces, so a
request in flight keeps the stack it started with.

## Errors and masking

Every hook and terminal function returns `Result<_, RequestError>`.
`RequestError` holds one of three things:

- a message (`RequestError::new`), which the client sees as -32603 with
  that text, even when the server masks errors;
- a `ProtocolError` (`RequestError::protocol`, or `?` on an rmcp
  `ErrorData`), which the client sees unchanged;
- any other error (`?` on it), which the client sees as -32603 with
  either its text or, when the server masks errors, "the tool failed with
  an unexpected error" (or resource, prompt, request).

A tool's, resource's, or prompt's unexpected error reaches middleware as an
`Err` whose `cause()` returns the original error, so a retry middleware
can look at it, as Python's `RetryMiddleware` looks at `__cause__`.
`ToolError::new`, `PromptError::new`, and `ResourceError::new` reach
middleware as a message, so a middleware that separates protocol errors
from handler failures sorts all three the same way.

Masking happens once, in `Handler::dispatch`, after the chain:
`Hooked::settle(outcome, mask)`.  For `tools/call`, any error but a
`ProtocolError` becomes a `CallToolResult` with `isError: true`, as
Python's `ToolError` does; a `ProtocolError` (unknown tool, -32602) stays
a protocol error.  For every other request, the error becomes a
`ProtocolError`.  The unexpected error is logged at warn level when it is
settled, so it is logged once however many middleware saw it.

A panic in any hook or terminal function, or in the `Display` of an
error that settling writes to the log or the result, is caught in
`dispatch` with `catch_unwind` and answered with -32603, and the server
keeps serving.  Settling runs inside the same `catch_unwind` as the
chain for that reason.  A
notification hook that fails or panics is logged and dropped.

Inside a tool, `?` on an rmcp `ErrorData` is an unexpected error (an
`isError` result), as a Python tool's `McpError` is.  The blanket
`From<E: Error>` downcasts `ErrorData` to a protocol error only for
middleware, which builds a `RequestError` with `?`; the tool's own
error goes through `ToolError`, which keeps it as the cause.

## Lists

A list's terminal function answers with every item.  The list hook gets
and returns a `Vec` of the protocol type (`Vec<protocol::Tool>` and so
on), and `Operation::page` cuts the page from what the outermost
middleware returned.  The hook owns its `Vec`, so nothing it returns is
shared with the registry or another request.  An empty `Vec` serializes
as `[]`, as every list result in rmcp does.

## Lookups

`ServerHandle::get_tool(name)` and the other three return the protocol
definition of one registered component, or `None`, read straight from the
registry.  They run no middleware, so a hook can look up the tool a call
names, and read its tags under `_meta.fastmcp.tags`, even when a list hook
hides the tool.  `get_resource` matches only a fixed resource's URI;
`get_resource_template` returns the template that a URI matches.

## Notifications

rmcp hands each notification to a separate `ServerHandler` method with no
request id, so `server/handler.rs` forwards `on_cancelled`, `on_progress`,
`on_initialized`, `on_roots_list_changed`, and `on_custom_notification` to
`Handler::notify(method, params)`.  `notify` runs `on_message` and
`on_notification` with a `Message` whose `context()` is `None`.  The end
of the chain does nothing: rmcp has already acted on a cancellation
before it calls `on_cancelled`.

rmcp drops a notification that arrives before the first request other
than discovery, so middleware never sees one.

Over Streamable HTTP no notification reaches the hooks.  `http_service`
serves statelessly (`with_legacy_session_mode(false)` and
`NeverSessionManager` in `transport/http.rs`), and in that mode rmcp's
`StreamableHttpService` answers a notification POST with 202 and drops
it, so no `ServerHandler` method runs.  To run the hooks there,
`HttpService::handle` would have to read the body of a POST that passed
the Host, Origin, and bearer checks, and when it is a JSON-RPC
notification, call `Handler::notify` with its method and params before
passing the same bytes on to rmcp.

## Task results

`on_call_tool` returns a `CallToolResponse`, which is either a
`CallToolResult` or a `CreateTaskResult`.  The tasks extension's
interceptor runs inside the terminal function, so a task result comes back
through every `on_call_tool` hook unchanged unless a hook changes it.

`ToolCallNext::run` and `ServerHandle::call_tool` return a failed tool as
`Err(RequestError)`, because the server settles it only at the end of the
request.  An extension that runs a call outside the request, as the
tasks extension does for a background task, calls
`RequestError::into_tool_response(&ctx)` to get the `isError` result the
client would have received, masked and logged the same way.

## Notes for later workstreams

- Mounting (14): a mounted server's requests call
  `middleware::run(child_handle, operation, ctx)`, so the child's
  middleware runs inside the parent's, as in Python.
- Visibility and auth (15, 16): `check_resource_access` is the hook a
  resource authorization rule overrides; it runs before
  `on_read_resource`.  A list hook can filter on a definition's tags.
  Python's server-level `_check_resource_access` has no public port yet.
- Built-in middleware (17): see "Built-in middleware" below.
- Completion (8): `completion/complete` runs `on_complete` and today
  answers -32601 at its terminal function in `completion/serve.rs`.
- Tasks (24): see Task results.

## Differences from Python

- Python's generic hooks get a `MiddlewareContext` with a mutable
  message; here `Message` is read-only, and only the typed hooks change
  params.  A generic hook can pass on, retry, or fail a request, but it
  cannot answer one, because it cannot build a `Reply`.
- A notification's `Message` has no `Context`, because rmcp passes none.
- List hooks return the protocol definitions, not components.
- An unknown tool is a -32602 protocol error, not an `isError` result.
- `check_resource_access` runs before `on_read_resource` for every read,
  as its own step in the chain.  Python calls it from the default
  `on_read_resource`, so a Python override that does not call `super()`
  skips the check.
- There is no `on_initialize`.  A 2026-07-28 server has no `initialize`
  request; `server/discover` runs `on_discover`.
- Python has no `on_complete`.  The port adds one, and until completion
  lands, its terminal function answers -32601.
- Over Streamable HTTP, notifications reach no hook (see Notifications).
- `server/discover` runs through `dispatch`, so it gets a span and the
  server's identity in `_meta`, and `on_discover` can change its result.
  `Context::kind()` reports `RequestKind::Custom` for it.

## Built-in middleware

`middleware/builtin/` holds the ports of Python's built-ins, one file per
middleware, all written against the public hooks.  They are re-exported
from `fastmcp::middleware`.

- Logging, timing, rate limiting, error handling, and retry use the generic
  hooks, which can pass on, refuse, observe, and run a request again.
  Response limiting, tool injection, usage, and dereferencing need a
  typed hook, because they read or change a result.
- Retry runs `next.run(message.clone())` again.  It reads the error's
  `cause()` chain, so a handler's `io::Error` is found under whatever wraps
  it.  The wait races `ctx.cancelled()`.
- Text of an error: `Context::mask_error_details` is crate-private, so
  only the built-ins apply the masking rule (`builtin::visible_text`): a
  message or a protocol error is shown, and an unexpected error is hidden
  when the server masks, unless the middleware has `error_details(true)`.
  A notification has no `Context`, and its errors are hidden by default.
- A tool timeout (`Tool::timeout`, `ToolTimeoutMiddleware`) shares
  `builtin::within` and `timed_out_message`.  Dropping the handler's future
  at the deadline cancels an async handler at its next `.await`.  It does
  not stop a `#[tool(blocking)]` function: dropping a `JoinHandle` leaves
  the closure running on the blocking pool, and so it does for any
  closure run through `tokio::task::spawn_blocking`.  What does happen at
  the deadline is that the call's `Context` (a `with_limit` copy that the
  timeout owns) becomes cancelled, so `ctx.is_cancelled()` and
  `ctx.cancelled()` are true, and a function that checks them stops
  itself.  `tools::attempts` counts the blocking closures that
  `__private::spawn_blocking` starts for each attempt, in a task-local, and
  registers the count in the request's values, so `RetryMiddleware` refuses
  to start another attempt while an earlier one's count is above zero.  A
  closure run with `tokio::task::spawn_blocking` directly is not counted.
  The answer is a tool error, not Python's JSON-RPC -32000, so it is a
  message and `is_transient` never matches it.
- Tool injection sets the injected tool in the request's values
  (`InjectedCall`) and calls `next`; `ServerHandle::call_tool`, the end of
  the chain, runs it in place of a registered tool of that name.  So the
  middleware after the injecting one, and the extensions, handle the call.
  That matches Python, where the server's own lookup finds injected tools.
  `ServerHandle::get_tool` has no request to read, so it does not find
  them; workstream 15's auth middleware must resolve a tool through
  `Context` when it runs before the injecting middleware.  The guard
  (`Access`) is a stand-in for the auth checks of workstream 15, which
  should replace it with `AuthCheck`.
- Rate limiting: the token bucket is `governor`'s keyed GCRA limiter, with
  `retain_recent` every 256 requests; the sliding window is a
  `VecDeque` of `tokio::time::Instant` per client, swept at the same
  rate.  Tests move time with `FakeRelativeClock` and with tokio's paused
  clock.
