# Design note: the server foundation

This note fixes the public names that the later workstreams build on: the
live registry, the change bus, request dispatch, the extension seam, the
lifespan, and the request context.  It describes the code as it is; the
user guide pages [running.md](../running.md) and
[context.md](../context.md) show the same API from the user's side.

## Live registry

`FastMCP` holds one field, a `ServerHandle`.  The handle is an `Arc` of the
shared state: the components and options behind one `RwLock`, the cached
`ServerConfig` and request-state codec, the change bus, and the lifespan.
A clone of a `FastMCP` is therefore the same server, as a Python `FastMCP`
object is.  The builder methods write through the handle, so a builder call
after serving starts changes the running server.  Until the server first
serves or starts, a builder checks nothing and serving checks everything,
so components and their state register in any order.  After that, `tool`,
`resource`, `prompt`, and `request_state_key` run the checks the handle's
`add_*` methods run, and log a refused change at error level, because a
builder returns `Self`; `extension` is refused outright.

| Name | What it is |
| --- | --- |
| `FastMCP::handle() -> ServerHandle` | The shared registry. |
| `ServerHandle::name()` | The server's name. |
| `ServerHandle::add_tool`, `add_resource`, `add_prompt` | Add a component, with the checks serving runs; each returns `Result<(), Error>`. |
| `ServerHandle::remove_tool`, `remove_resource`, `remove_prompt` | Remove a component; each returns whether there was one, and announces the change only then. |
| `ServerHandle::notify_tools_changed`, `notify_prompts_changed`, `notify_resources_changed` | Announce a list change that the registry did not make. |
| `ServerHandle::notify_resource_updated(uri)` | Announce that a resource's contents changed. |
| `ServerHandle::subscribe() -> Changes` | A receiver of list changes. |
| `ServerHandle::call_tool(params, ctx)` | Runs a tool the way `tools/call` ends, with no middleware or interceptor. |

`freeze(bool) -> Result<Frozen, Error>` keeps its signature and still runs
every check before a transport serves.  `Frozen` is now
`{ server: ServerHandle, shutdown }`; `shutdown` stays a public field of
the crate-private struct for the HTTP transport.

`ServerHandler::get_info` reads a `ServerConfig` that is built once and
rebuilt only after a change, because rmcp calls `get_info` several times
per request.  Each change bumps a generation counter in the components,
under the write lock.  The config is built from the extensions' settings,
which are user code and run without the lock, so the components can change
while it is built; it is cached under the generation read before the
settings, and a cached value whose generation is not current is never
used.  The request-state codec is cached the same way, so live and
detached contexts seal with the key the options name now.

The server always advertises `tools`, `resources`, and `prompts`, with
`listChanged` on each and `subscribe` on resources, because components can
arrive after the first `server/discover` and the change bus feeds every
`subscriptions/listen` stream.  See [Subscriptions](#subscriptions).

## Change bus

`Changes::recv()` returns the next `Changed`, a struct of three booleans
(`tools`, `resources`, `prompts`), or `None` once the server is gone.  The
bus is a `tokio::sync::broadcast` channel with room for 64 changes; a
receiver that falls further behind gets `Changed::ALL`, which means every
list may have changed.  A change to options alone publishes nothing.

## Subscriptions

`subscriptions/listen` is the only way a 2026-07-28 client hears a change;
`resources/subscribe` is legacy and rmcp answers it with method not found.
rmcp parses the request, reduces the client's filter to the capabilities
the server advertises, sends the acknowledgment, tags each notification
with the subscription ID, and rejects one the filter leaves out.  The code
is in `subscriptions/`.

`accepted_subscription_filter` accepts the request and, at that moment,
subscribes a receiver to the change bus and one to the bus of
`notify_resource_updated` URIs, and queues them on the `Handler` with the
filter.  `listen` takes them back.  rmcp makes one handler for each
stateless request, so over HTTP the queue holds only that request's stream:
streams of other clients cannot take it, and an acknowledgment that fails
leaves nothing behind.  Over stdio one handler serves the connection, and
its queue holds that connection's accepted streams.  The receivers are made
before the acknowledgment so that a change made the moment the client reads
it is not lost.  The stream sends the notifications of each change to its
sink and ignores the ones its filter leaves out.  A receiver that lagged is
told every list changed, or that every URI it watches changed.  The stream
ends when the client cancels, or when the shutdown token is cancelled,
which ends it with rmcp's graceful result; a failed send ends it with an
error instead.  `serve_http` cancels the token when it shuts down, and an
embedded `HttpService` cancels it in `HttpService::shutdown()`, which the
application calls from its graceful-shutdown future.

Anything that changes a list, such as the provider and mount work to come,
publishes through `ServerHandle::update` or `notify_*` and reaches the
streams with no further code.

## Dispatch

Each `ServerHandler` method in `server/handler.rs` is one line: it wraps its
request in an `Operation` and calls `Handler::dispatch`.

```text
trait Operation: Send + Sized + 'static {
    type Output: Identified + Send;
    fn incoming(&self) -> Incoming<'_>;
    fn cursor(&self) -> Option<String> { None }
    fn answer(self, ctx: Context) -> impl Future<Output = Result<Self::Output, RequestError>> + Send;
    fn page(output: Self::Output, cursor: Option<&str>, options: &Options) -> Result<Self::Output, ProtocolError> { Ok(output) }
}
```

`dispatch` builds the `Context` and the request's span, runs
`middleware::run(server, operation, ctx)`, settles its error into what the
client sees (see [middleware.md](middleware.md)), pages the result, and writes the server's
identity into the result's `_meta`.  It catches a panic in the span hooks
and the chain, interceptors and extension methods included, and answers
with an internal error (-32603), so no request goes unanswered.  A list's terminal function answers
with every item, and `page` cuts the page after the chain, as Python
FastMCP does, so middleware that filters or adds items sees the whole
list.  `page` sorts the list by key (name, URI, or URI template), as the
Go port does, and a cursor is the base64 of the JSON of the last key of the
page before, so a change between two pages repeats and skips nothing that
sorts after the cursor.  Python FastMCP lists in registration order and
pages by offset.  Lists and calls read the same registry in the same order: a name
registered twice lists and calls the later component, and a URI that a
fixed resource and a template both match reads the fixed one.  After the
last middleware, the chain calls `answer`, the terminal function, which
lives in the component's `serve.rs` (`tools/serve.rs`,
`resources/serve.rs`, `prompts/serve.rs`).  Registries live in each
component's `registry.rs`.

A request that rmcp parses into a typed request but that an extension
serves (`tasks/get`, `tasks/update`, `tasks/cancel`, `skills/list`,
`skills/get`, `resources/directory/read`) goes through `Handler::extension_request`, which serializes
the parameters and dispatches them to the extension method of that name.
Every other method arrives through `on_custom_request`.

## The registry's lock

The registry is one `std::sync::RwLock`.  No code calls user code while it
holds the lock: an extension's `identifier` and `methods` are read once,
when it is registered, before the lock is taken; `settings` and `start` run
on a clone of the
extension list taken out of the lock; a `State<T>` value is cloned after
the lock is released; handlers, span hooks, and interceptors run on clones.
An extension that reads or changes the server from one of its methods
would deadlock otherwise.  A test checks each of these with `try_write`.

## Extension seam

`fastmcp::extension` holds the port of Python FastMCP's `ServerExtension`.

| Name | What it is |
| --- | --- |
| `trait ServerExtension` | `identifier`, `settings`, `methods`, `intercept_tool_call`, `start`, `stop`; every method but `identifier` has a default. |
| `FastMCP::extension(e)` | Registers an extension; refused and logged once the server serves or starts. |
| `Method::new(name, handler)` | A request method: params deserialize as `P`, the result serializes from `R`. |
| `ToolCallNext::run(params, ctx)` | The rest of a `tools/call`: the later interceptors, then `ServerHandle::call_tool`. |
| `StartError` | `Box<dyn std::error::Error + Send + Sync>`. |
| `Error::InvalidExtension`, `Error::ExtensionStart` | A malformed or clashing extension; a failed start. |

Every method but `identifier` has a default, so a method added later does
not break an implementer.  The trait's methods that return futures are
declared as
`fn ... -> impl Future + Send` and implemented with `async fn`; a private
object-safe trait with a blanket implementation boxes them for storage.

Interceptors run after the middleware chain, the first registered
outermost.  `ToolCallNext` is `'static` and `Clone`, so an extension can
keep it and run the call later with a detached context.

Checks at freeze and at `start`: an identifier is `{prefix}/{name}` with
both parts non-empty and not repeated; an extension serves no protocol
method that fastmcp answers (the list is `PROTOCOL_METHODS` in
`extension/method.rs`) and no method another extension serves.

Skills are the first user: the first `FastMCP::skill` or `skill_source`
registers an internal extension under `io.modelcontextprotocol/skills` that
declares `directoryRead` and serves `skills/list`, `skills/get`, and
`resources/directory/read`, so an application extension with that identifier fails
the duplicate-identifier check in either order.

## Lifespan

`FastMCP::start() -> Result<Running, Error>` starts each extension in
registration order, or joins a lifespan that is already running.
`Running::stop()` leaves it; the last holder to leave stops the extensions
in reverse order, waiting at most 30 seconds for each before it logs a
warning and moves on.  When a `start` fails, the extensions already
started stop, in reverse, and `start` returns `Error::ExtensionStart`.

Both are cancel-safe.  The lifespan records each extension as it starts
and removes it as its stop begins.  A `start` or a `stop` whose caller
stops waiting, or that an extension's panic unwinds, drops a guard that
spawns a task to stop the extensions still recorded, unless a later
`start` holds the lifespan by then; the next `start` stops anything that
task has not reached before it starts again.  `Running` records whether it
has left the lifespan, so a stop cancelled before it left leaves through
`Running`'s `Drop`, and one cancelled after never leaves twice.  The
normal path spawns nothing and does not yield, so a stop with nothing to
wait for finishes in one poll.

Dropping a `Running` spawns the stop on the current tokio runtime.  When
that runtime is shutting down, the task never runs and the extensions do
not stop; `serve_http` stops its `Running` on its error path too, and the
user guide tells applications to stop theirs before `main` returns.

`serve_io`, `run_stdio`, the in-memory client, and `serve_http` (so
`run_http` and `run`) hold the lifespan while they serve.  `http_service()`
does not, because the application owns the serving loop, as in the Go
port; the application calls `start` and `stop`.  So that a missing `start`
is not silent, the first handler a server makes logs a warning when the
server has an application's extension and its lifespan has never started.
Every other transport starts the lifespan before it makes a handler.

## Request context

`Context` reads from one of two sources: a live rmcp `RequestContext`, or a
detached `RequestSnapshot`.

| Name | What it is |
| --- | --- |
| `Context::snapshot() -> RequestSnapshot` | The request's ID, method, `_meta`, HTTP headers, and access token; serializable. |
| `Context::detached(server, snapshot, sink, cancel)` | A context for work that outlives its request. |
| `trait ContextSink` | Where a detached context sends `log` and `progress`; `()` drops both. |
| `RequestKind` | The kind of request, from its method; `Custom` for extension methods. |
| `AccessToken` | The verified token; a live context reads it from the HTTP request's extensions, where the authentication layer puts it. |
| `Context::{method, kind, server, meta, peer, access_token}` | Accessors; `peer` is `None` for a detached context. |
| `CancellationToken` | Re-exported from `tokio-util` for `Context::detached`. |

Elicitation in a detached context needs no sink method: the tool's round
ends with an input-required result, which the extension running the tool
delivers.

## Span seam

`dispatch` runs each request in a `tracing` span with the target
`fastmcp::telemetry` and the name `request`, whose fields are the
OpenTelemetry attributes Python FastMCP records, with `otel.name` (the
method), `otel.kind` (`server`), and `fastmcp.span.seam=true`
(`telemetry/server.rs`, `RequestTrace`).  The span's outcome is recorded
after the whole middleware chain, from the error the client receives, so a
middleware that fails or gives up on a request ends the span as an error,
and a panic ends it as the internal error.

The terminal function of the chain is `telemetry::route`, which runs the
component.  It finds the request span in the context, not as the current
span, so a span a middleware opens does not split the request.  It
claims the span with a compare-and-swap, renames it after the component,
and records the component's attributes, as Python's `server_span` does
inside the middleware; a drop guard releases the claim when the route ends
or is dropped, as Python's `finally` does, so a retry claims the span
again.  A request sent through `middleware::run` while the span is
claimed records an `internal` span, and a route with no request span in
its context, such as one with a detached context, records a `server` span.
Those spans record their own outcome, masked as the server that answers
the route masks errors, because the request span records the outcome only
of its own server.  The route looks the component up only when a
subscriber records the span, so a server with no telemetry pays for no
lookup.

`fastmcp::telemetry::Telemetry` is the hook trait for the work `tracing`
fields cannot do: setting a span's parent from `_meta`, renaming a span
after OpenTelemetry built it, adding the `exception` event, and writing a
client span's trace context into `_meta`.  `FastMCP::telemetry` and
`ClientBuilder::telemetry` register hooks; `FastMCP::on_request_span(hook)`
registers a hook with only `request_span`.  The client records its spans in
`telemetry/client.rs`.  `fastmcp-sdk-otel` implements the trait; see
[telemetry.md](../telemetry.md).

## Crates

Each companion crate's library is named after the crate without `-rs`:
`fastmcp_tasks`, `fastmcp_auth`, `fastmcp_oauth`, `fastmcp_auth_providers`,
`fastmcp_store_file`, `fastmcp_store_redis`, `fastmcp_store_encrypted`,
`fastmcp_events`, `fastmcp_otel`, `fastmcp_openapi`.  Each is a skeleton
that links its dependencies, with `publish = false` so that release-plz
does not publish an empty crate; the workstream that gives a crate its code
removes the line.  The workspace depends on fastmcp-sdk with
`default-features = false`, and each crate that uses fastmcp-sdk names the
features it needs, so a companion crate never turns fastmcp-sdk's defaults
back on for an application that turned them off.  `fastmcp-sdk-jwt-backends` is unpublished and
builds `jsonwebtoken` with `aws_lc_rs` and `rust_crypto` both on.  The
workspace MSRV is 1.99, which docket-rs needs.
