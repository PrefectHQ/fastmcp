// Package otel records a server's and a client's requests as OpenTelemetry
// spans and metrics, with the span names, attributes, and metric that
// Python FastMCP emits, so the same dashboards work for both.
//
// [NewTelemetry] returns the server side, set with [fastmcp.WithTelemetry]:
// one SERVER span per request, named after its method and renamed for the
// tool or prompt it calls, with INTERNAL spans for the calls a request
// makes inside the server and to the servers mounted on it.
// [ClientMiddleware] returns the client side, added with
// [client.WithMiddleware]: a CLIENT span per call, read, get, and list,
// and the trace context in the request's _meta. [NewUsageRecorder]
// records [middleware.UsageMiddleware]'s reports on the
// mcp.server.operation.duration histogram.
//
// The package uses only the OpenTelemetry API. It records nothing until
// the program installs an SDK, globally or with [WithTracerProvider] and
// [WithMeterProvider].
//
// It is a separate module, so that programs that do not use it do not
// require OpenTelemetry.
package otel
