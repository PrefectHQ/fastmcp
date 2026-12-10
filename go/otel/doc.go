// Package otel records a server's and a client's requests as OpenTelemetry
// spans and metrics, with the names and attributes Python FastMCP uses.
//
// It is a separate module, so that programs that do not use it do not
// require the OpenTelemetry API. The package holds no code yet.
package otel
