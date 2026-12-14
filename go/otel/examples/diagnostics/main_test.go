package main

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

func TestClientAndServerTracing(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tracing.Shutdown(context.Background()) })
	c := fastmcptest.Connect(t, diagnostics(tracing), client.WithMiddleware(otel.ClientMiddleware(otel.WithTracerProvider(tracing))))
	got, err := client.CallToolAs[string](t.Context(), c, "ping", nil)
	if err != nil || got != "pong" {
		t.Fatalf("got %q, %v", got, err)
	}
	spans := exporter.GetSpans()
	if len(spans) < 2 {
		t.Fatalf("got %d spans", len(spans))
	}
	parent, child := spans[len(spans)-1], spans[len(spans)-2]
	if child.Name != "tools/call ping" || child.Parent.SpanID() != parent.SpanContext.SpanID() {
		t.Fatalf("got %v", spans)
	}
	if _, err := c.CallTool(t.Context(), "fail_tool", nil); err == nil {
		t.Fatal("expected a tool error")
	}
}
