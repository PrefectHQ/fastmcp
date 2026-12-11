---
title: Telemetry
description: Record OpenTelemetry traces of a server's requests and a client's calls, with the span names and attributes Python FastMCP records, and a histogram of request durations.
---

The `otel` module records OpenTelemetry traces for a server's requests and
a client's calls, and a histogram of request durations. It records the
span names and attributes that Python FastMCP records, so traces from Go
and Python servers read the same in one backend. It is a separate module,
so a server that does not use it does not depend on OpenTelemetry:

```sh
go get github.com/prefectlabs/fastmcp-go/otel
```

## Server spans

`fastmcp.WithTelemetry` gives a server a `fastmcp.Telemetry`, and
`otel.NewTelemetry` returns the OpenTelemetry one:

```go
s := fastmcp.New("weather", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
```

With no options, `NewTelemetry` uses the tracer provider that
`otel.SetTracerProvider` from `go.opentelemetry.io/otel` installed, as
Python uses the global one. Spans come from the instrumentation scope
`fastmcp`, `otel.ScopeName`.

Each request gets one SERVER span. It starts before the server's
middleware runs, named for the method, with the attribute
`fastmcp.span.seam=true`. When the request reaches a component, the span
is renamed for it and gets the component's attributes:

| Request | Span name | Attributes beyond the common ones |
| --- | --- | --- |
| `tools/call` | `tools/call {name}` | `gen_ai.tool.name`, `gen_ai.operation.name=execute_tool` |
| `resources/read` | `resources/read` | `mcp.resource.uri` |
| `prompts/get` | `prompts/get {name}` | `gen_ai.prompt.name` |
| `tools/list` and the other lists | the method | |
| anything else | the method | |

The common attributes are `mcp.method.name`, `fastmcp.server.name`,
`mcp.protocol.version`, `jsonrpc.request.id`, the network attributes of
the transport (`network.transport` is `pipe` for stdio, and `tcp` with
`network.protocol.name=http` and its version for HTTP), and `enduser.id`
and `enduser.scope` when the request carries an access token. A component
the server serves adds `fastmcp.component.type`, `fastmcp.component.key`
in Python's form, such as `tool:forecast@`, and `fastmcp.provider.type`.
Notifications get no span.

`ToolTimeoutMiddleware` runs the rest of the chain on a goroutine of its
own, and answers at its limit whether the call has reached the tool or
not. A call it times out before the call reaches the tool still gets the
span name `tools/call {name}` and the attributes in the table, but not
the component's attributes, which come from looking the tool up when the
call reaches it.

A failed request sets the span's status to Error, adds an `exception`
event, and sets `error.type` and `rpc.response.status_code` to the
JSON-RPC error code. A tool that fails, or a `*fastmcp.Error` from
middleware on a tool call, sets `error.type=tool_error`, with the tool
error's text as the status description. A tool error result that a tool
or middleware returns without an error is not a failure, as in Python.

## Mounted servers and calls inside a request

A request that a mounted server serves gets a `delegate {name}` INTERNAL
span under the parent's span, and the mounted server's own INTERNAL span
under that. The parent's span reports `fastmcp.provider.type` as
`FastMCPProvider` and the component's name in the mounted server as
`fastmcp.delegate.original_name`, `fastmcp.delegate.original_uri`, or
`fastmcp.delegate.original_uri_template`. A mounted server without
telemetry of its own records with its parent's:

```go
gateway := fastmcp.New("gateway", fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(tracing))))
weather := fastmcp.New("weather")
fastmcp.AddTool(weather, "forecast", func(_ context.Context, in cityArgs) (string, error) {
	return "Sunny in " + in.City, nil
})
gateway.Mount(weather, fastmcp.WithNamespace("weather"))
```

A tool that calls `fastmcp.CallTool`, `fastmcp.ReadResource`, or
`fastmcp.GetPrompt` gets an INTERNAL span for each call, under the
request's span. `otel.Suppress` leaves such a call out of the trace:

```go
fastmcp.AddTool(s, "forecast", func(ctx context.Context, _ struct{}) (string, error) {
	// This read is the tool's own business, so it gets no span.
	cities, err := fastmcp.ReadResource(otel.Suppress(ctx), "data://cities")
	if err != nil {
		return "", err
	}
	return "Sunny in " + cities.Contents[0].Text, nil
})
```

## Masked errors

Each span records an error as the server it belongs to shows it to a
client, which `Server.ErrorResponse` returns. The request's SERVER span
records what the client receives. The spans of a mounted server, its
INTERNAL span and the `delegate` span above it, record what that server
sends its parent: under `fastmcp.WithMaskErrorDetails` on the mounted
server, the masked message, such as `Error calling tool 'lookup'`, and
the error's own text when only the parent masks, as Python's spans do. A
panic is recorded as the internal error the client receives. To keep a
secret in an error's text out of every span, mask errors on every server
that can fail with one.

## Client spans

`otel.ClientMiddleware` records a CLIENT span for each call a client
makes, named as the server's span is, and sends the span's trace context
in the request's `_meta` as `traceparent` and `tracestate`. The server
then records its span as a child of the client's:

```go
c, err := client.Connect(ctx, s.InMemory(),
	client.WithMiddleware(otel.ClientMiddleware(otel.WithTracerProvider(tracing))))
```

The middleware records `tools/list`, `tools/call`, `resources/list`,
`resources/templates/list`, `resources/read`, `prompts/list`,
`prompts/get`, `skills/list`, and `skills/get`, and sends the trace
context with calls, reads, gets, and the skills requests, as Python's
client does. Put it first in `client.WithMiddleware`, so that it is the
outermost and its span covers the others. A tool call that asks the user
for input over several rounds is one span.

## Trace context

A server's span takes its parent from the `traceparent` and `tracestate`
in the request's `_meta`, in the W3C Trace Context format. A span already
current in the request's context, such as the HTTP server span from your
HTTP instrumentation, becomes the parent when `_meta` carries none, and a
link with `fastmcp.link.kind=http_ambient` when it does. The server does
not read trace headers from HTTP requests itself: wrap `Server.Handler`
in your HTTP instrumentation, such as `otelhttp.NewHandler`, as Python
FastMCP leaves that to the ASGI instrumentation.

## Modes

The environment variable `FASTMCP_TELEMETRY_MODE`, `otel.ModeEnv`, or the
option `otel.WithMode`, sets what telemetry does:

- `native`, the default, records spans and propagates trace context.
- `propagation_only` records no spans of its own. The server continues
  the caller's trace in the handler's context, and the client sends its
  caller's trace context, so a handler's own spans join the caller's
  trace.
- `off` records nothing and propagates nothing.

The variable is read when `NewTelemetry` or `ClientMiddleware` runs, and
an unknown value panics there. `otel.Suppress` makes a context record as
`propagation_only` for one call.

## Usage metrics

`otel.NewUsageRecorder` returns a `middleware.UsageRecorder` that records
the `mcp.server.operation.duration` histogram, in seconds, with Python's
bucket boundaries and attributes. `middleware.NewUsageMiddleware` calls it
for every tool call and prompt get:

```go
recorder, err := otel.NewUsageRecorder(otel.WithMeterProvider(metrics))
if err != nil {
	log.Fatal(err)
}
s := fastmcp.New("weather", fastmcp.WithMiddleware(middleware.NewUsageMiddleware(middleware.UsageOptions{
	Recorder: recorder,
	UserID:   middleware.UserIDOmit,
})))
```

With no options, it uses the meter provider that `otel.SetMeterProvider`
installed. [Middleware](middleware.md#usage-metrics) explains how the user
is reported.

## Cost

Without an OpenTelemetry SDK installed, the tracer provider is a no-op
and records nothing, but the telemetry still builds each span's
attributes, which costs about 20 allocations per request. `ModeOff` costs
2 allocations per request. A recording span also lists the server's
components to resolve the one the request reaches.

## Differences from Python FastMCP

- Telemetry is a server option. Python instruments every server once the
  OpenTelemetry API is installed.
- `error.type` on a failed request is the JSON-RPC error code the client
  sees, such as `-32603`, where Python records the exception's class name
  for an exception that is not an MCP error. The `exception` event has no
  stack trace, and its `exception.type` is the same code.
- On a client span, `error.type` of an error that is not a JSON-RPC error
  is its Go type as `%T` formats it, where Python records the
  exception's class name.
- A span's status description is the text the client receives, as in
  Python, so it differs where the two servers send different text. An
  unmasked tool error is the error's own text, where Python prefixes
  `Error calling tool 'name': `; a missing resource is `Resource not
  found`, where Python adds the URI; and a masked error of a mounted
  tool names the tool as the client called it, where Python uses the
  mounted server's name for it.
- No span has `mcp.session.id`. A 2026-07-28 request has no session, and
  Python records a new random ID for each request.
- The `delegate` span covers the mounted server's routing after its
  middleware, where Python's covers its middleware too. A mounted server
  that does not serve the component records no span, where Python
  records an INTERNAL `resources/templates/list` span for each mounted
  server that a read of a URI nothing serves searches.
- There are no `fastmcp.proxy.*` attributes, because the Go server has no
  proxy provider.
- The mode is read when the telemetry is built. Python reads
  `fastmcp.settings.telemetry_mode` on each request, so a change to it
  takes effect at once.
