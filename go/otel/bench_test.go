package otel_test

import (
	"testing"

	"go.opentelemetry.io/otel/trace/noop"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// BenchmarkToolCall measures a tool call over an in-memory connection
// without telemetry, and with it but no SDK installed, so the difference
// is what the package costs a program that exports nothing.
func BenchmarkToolCall(b *testing.B) {
	cases := []struct {
		name   string
		server []fastmcp.ServerOption
		client []client.Option
	}{
		{name: "without telemetry"},
		{
			name:   "no SDK",
			server: []fastmcp.ServerOption{fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithTracerProvider(noop.NewTracerProvider())))},
			client: []client.Option{client.WithMiddleware(otel.ClientMiddleware(otel.WithTracerProvider(noop.NewTracerProvider())))},
		},
		{
			name:   "off",
			server: []fastmcp.ServerOption{fastmcp.WithTelemetry(otel.NewTelemetry(otel.WithMode(otel.ModeOff)))},
			client: []client.Option{client.WithMiddleware(otel.ClientMiddleware(otel.WithMode(otel.ModeOff)))},
		},
	}
	for _, bc := range cases {
		b.Run(bc.name, func(b *testing.B) {
			s := fastmcp.New("bench", bc.server...)
			stock(s)
			c := fastmcptest.Connect(b, s, bc.client...)
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				if _, err := c.CallTool(ctx, "greet", nameArgs{Name: "x"}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
