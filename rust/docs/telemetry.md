# Telemetry

A fastmcp-sdk server records one span for each request it answers, and a
client records one span for each request it sends, with the names and
attributes Python FastMCP gives them.  The spans are `tracing` spans, so
they show up in any `tracing` subscriber.  The `fastmcp-sdk-otel` crate
exports them to OpenTelemetry and carries the trace context from a client
to a server in each request's `_meta`, so a trace follows a tool call
from the client into the server.

## Export spans to OpenTelemetry

Add `fastmcp-sdk-otel` (its library is `fastmcp_otel`) and an
OpenTelemetry SDK.  Register a `fastmcp_otel::Telemetry` on the server
and on the client, and install its `layer` in the `tracing` subscriber
with your tracer:

```rust
use fastmcp::{Context, FastMCP, client::Client, protocol::JsonObject, tools::Tool};
use fastmcp_otel::Telemetry;
use opentelemetry::trace::{SpanKind, TracerProvider as _};
use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider};
use serde_json::json;
use tracing_subscriber::layer::SubscriberExt as _;

// One thread, so the subscriber `set_default` installs sees the server's tasks.
#[tokio::main(flavor = "current_thread")]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let exporter = InMemorySpanExporter::default();
    let provider = SdkTracerProvider::builder()
        .with_simple_exporter(exporter.clone())
        .build();
    let telemetry = Telemetry::from_env()?;
    let layer = telemetry.layer(provider.tracer(fastmcp_otel::SCOPE));
    let _default = tracing::subscriber::set_default(tracing_subscriber::registry().with(layer));

    let server = FastMCP::new("weather")
        .tool(Tool::new("forecast", |_: Context, _: JsonObject| async { "sunny" }))
        .telemetry(telemetry);
    let client = Client::builder().telemetry(telemetry).connect(&server).await?;
    client.call_tool("forecast", json!({})).await?;
    client.close().await?;

    // The server's span is a child of the client's.
    let spans = exporter.get_finished_spans()?;
    let call = |kind| spans.iter().find(|s| s.name == "tools/call forecast" && s.span_kind == kind);
    let (client_span, server_span) = (call(SpanKind::Client).unwrap(), call(SpanKind::Server).unwrap());
    assert_eq!(server_span.parent_span_id, client_span.span_context.span_id());
    Ok(())
}
```

A real service exports with an OTLP exporter instead of the in-memory
one, and sets the subscriber once with `tracing::subscriber::set_global_default`
or `tracing_subscriber::util::SubscriberInitExt::init`.  The layer
records only the spans' fields as attributes: no code location, thread,
target, or busy and idle times.  It leaves out rmcp's own spans, because
rmcp records one for each connection, and a request span under it would
not start a trace of its own.  It leaves out fastmcp's and rmcp's log
events, which would otherwise become events of the span they happen in:
fastmcp logs the text of an unexpected error that a server which masks
error details does not send.  Your own crate's log events stay.

## Modes

`Telemetry::from_env` reads `FASTMCP_TELEMETRY_MODE`, as Python does, and
returns `ModeError` for a value other than `native`, `propagation_only`,
or `off`; an unset or empty variable is `native`.  `Telemetry::new(mode)`
sets the mode in code.

| Mode | fastmcp's spans | Client sends trace context | Server continues it |
| --- | --- | --- | --- |
| `native` | exported | the client span's | as the server span's parent |
| `propagation_only` | not exported | the current span's | as the parent of the spans a handler records |
| `off` | not exported | no | no |

`propagation_only` stores the trace context with the request's span in
the span data of `tracing_subscriber`'s `Registry`, so it needs a
subscriber built on `tracing_subscriber::registry()`, as
`tracing_subscriber::fmt()` and `registry().with(..)` are.  Under any
other subscriber, the server does not continue the trace, and nothing
reports it.

`fastmcp_otel::Telemetry::filter` returns the filter `layer` uses, for a
`tracing-opentelemetry` layer you build yourself.

## Server spans

Each request runs in a `SERVER` span named after its method, with
`fastmcp.span.seam=true`.  Once the request reaches its component, the span
takes the component's name, as `tools/call forecast` or
`prompts/get greeting`, and its attributes:

| Attribute | Value |
| --- | --- |
| `mcp.method.name` | The request's method. |
| `fastmcp.server.name` | The server's name. |
| `mcp.protocol.version` | `2026-07-28`. |
| `jsonrpc.request.id` | The request's ID, a number or a string as the client sent it. |
| `network.transport`, `network.protocol.name`, `network.protocol.version` | `tcp`, `http`, and the HTTP version, for a request over HTTP; `network.transport=pipe` alone over stdio; none for a client in the same process. |
| `enduser.id`, `enduser.scope` | The access token's subject, or its client ID when it has none, and its scopes separated by spaces. |
| `fastmcp.component.type` | `tool`, `resource`, `resource_template`, or `prompt`; a list names the type it lists. |
| `fastmcp.component.key` | `tool:forecast@`, `resource:config://app@`, `template:users://{id}/profile@`, or `prompt:greeting@`; empty for a list, and the name or URI the request asked for when no component has it. |
| `fastmcp.provider.type` | `LocalProvider`, once the component resolves. |
| `gen_ai.tool.name`, `gen_ai.operation.name` | The tool and `execute_tool`, for a tool call. |
| `gen_ai.prompt.name` | The prompt, for a prompt get. |
| `mcp.resource.uri` | The URI, for a resource read. |

Routing records the component key and provider after access checks select
the component that handles the request. A read served by a public template
records that template even when an inaccessible fixed resource matches
the same URI. The request span closes when the response is ready, even
if a handler keeps its `Context`.

A request that fails ends its span with status `Error` and the text the
client receives as its description, with an `exception` event that has
`exception.type` and `exception.message`.  `error.type` is the JSON-RPC
error code, which `rpc.response.status_code` repeats, or `tool_error` for a
tool that failed. A rejected list cursor records the JSON-RPC error
returned to the client. When the server masks error details, the span has
the masked text. A middleware that gives up on a request, as a timeout does, ends the span
with the error it returns; a panic ends it as the internal error (-32603)
the client receives.

A request a handler sends through another server's middleware with
`middleware::run` records an `INTERNAL` span under the handler's span,
named and described in the same way.  Its error text is the one the server
it ran on shows: a server that masks error details masks its own spans,
even when the server that called it does not.

A mounted server's component runs in an `INTERNAL` span named
`delegate forecast`, with the component's name or URI as the mounted server
knows it, `fastmcp.provider.type=FastMCPProvider`, `mcp.method.name`, and
`fastmcp.component.key`, which is the URI template for a read that a
template serves.  The mounted server's own route records an `INTERNAL`
span under it, as `tools/call forecast`.  The request's span gets the
mounted component's attributes as the mounting server names it, as
`fastmcp.component.key=tool:weather_forecast@`, with
`fastmcp.provider.type=FastMCPProvider` and the name in the mounted
server as `fastmcp.delegate.original_name`, `fastmcp.delegate.original_uri`,
or `fastmcp.delegate.original_uri_template`.  A delegation that fails ends its
span as the request's span does, with the text the mounting server shows
its client. The mounted server's own span follows that server's masking
setting. Set `mask_error_details(true)` on each server whose spans should
hide unexpected errors. A masked child logs the component name when its
error crosses the mount.

A middleware may open spans of its own around the rest of the chain, as
`#[tracing::instrument]` does; the request keeps its one `SERVER` span,
and the component's spans stay under the middleware's. All attempts through
the same middleware chain update that request span, including concurrent
attempts and retries after a timeout. A separate call that the middleware
makes through the context gets its own internal span.

## Client spans

A client records a `CLIENT` span for each request it sends, named
`tools/call forecast`, `prompts/get greeting`, `resources/read`, or the
list method, with `mcp.method.name`, `fastmcp.component.key` (the name or
URI it asked for), `mcp.resource.uri`, `gen_ai.tool.name` and
`gen_ai.operation.name`, and `gen_ai.prompt.name`.  It sends the span's
trace context in the `_meta` of each tool call, resource read, and prompt
get, as Python does. The core list methods send no trace context. A tool
failure sets status `Error` and `error.type=tool_error`, with no exception
event. A request the
server refuses ends with the error code and an `exception` event. The lists
of tools, resources, templates and prompts record one span per list. Each
page of `skills/list` and each `skills/get` records a client span and sends its trace context in `_meta`. The `skills/get` span
records the skill URI in `mcp.resource.uri` and `fastmcp.component.key`.

## Usage metric

`fastmcp_otel::UsageRecorder::new(&meter_provider)` records what
`fastmcp::middleware::UsageMiddleware` reports on the
`mcp.server.operation.duration` histogram, in seconds, with the bucket
boundaries the OpenTelemetry MCP semantic conventions recommend, as
Python's `UsageMiddleware` does.  Pass it to `UsageMiddleware::new`.  Each
tool call and prompt get is a data point with `mcp.method.name`;
`gen_ai.tool.name` and `gen_ai.operation.name=execute_tool`, or
`gen_ai.prompt.name`, when the server has the component; `error.type` and
`rpc.status_code` when the call failed; `mcp.protocol.version`;
`fastmcp.server.name`; the `network.*` attributes the request's span has;
and `enduser.pseudo.id` or `enduser.id` for an authenticated user. A timeout
or cancellation that drops an operation inside the usage middleware records
its elapsed duration with `error.type=cancelled`. The recorder does not read
the telemetry mode.

## Your own telemetry

`fastmcp::telemetry::Telemetry` is the trait `fastmcp_otel::Telemetry`
implements.  Its methods see a request's span before the request runs in
it, the span's new name, a failure, and the `_meta` of each request a
client sends, and do nothing by default.  `FastMCP::on_request_span(hook)`
registers only the first.  fastmcp's spans have the `tracing` target
`fastmcp::telemetry`.  `fastmcp::telemetry::network_attributes(ctx)` gives
the `network.*` attributes of a request, for a metric of your own.

## Differences from Python FastMCP

- A span has no `mcp.session.id`, because a fastmcp-sdk server is
  stateless.
- `jsonrpc.request.id` keeps the ID's JSON type; Python records a string.
- The status text is what the server sends.  Python's server span has the
  exception's own text, so a tool's span reads `Error calling tool
  'failing_tool': ...` in Python and the tool's message in Rust.  A missing
  resource is error -32002 in fastmcp-sdk and -32602 in Python, and each
  span records its server's code.
- The `exception` event has `exception.type` and `exception.message` only.
  A Rust error has no stack trace to record, and `exception.type` is the
  span's `error.type`, not an exception class.
- A read of a URI that no resource serves records no span for searching
  the mounted servers' templates.  Python records an `INTERNAL`
  `resources/templates/list` span when the server mounts another.
- `subscriptions/listen` records no span: fastmcp-sdk answers it outside
  the request dispatch that opens a request's span.

`interop/otel_python.py` and `crates/fastmcp-sdk-otel/tests/interop_python.rs`
check these spans against Python FastMCP 4.2.8's, with `just interop`.
