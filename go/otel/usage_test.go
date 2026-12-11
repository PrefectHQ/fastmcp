package otel_test

import (
	"context"
	"maps"
	"net/http/httptest"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/middleware"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// usageServer returns a server with UsageMiddleware reporting to a
// UsageRecorder on reader's meter provider.
func usageServer(t *testing.T, reader sdkmetric.Reader, opts middleware.UsageOptions, serverOpts ...fastmcp.ServerOption) *fastmcp.Server {
	t.Helper()
	recorder, err := otel.NewUsageRecorder(otel.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))
	if err != nil {
		t.Fatal(err)
	}
	opts.Recorder = recorder
	s := fastmcp.New("usage-server", append(serverOpts, fastmcp.WithMiddleware(middleware.NewUsageMiddleware(opts)))...)
	stock(s)
	return s
}

// histogram returns the data points of mcp.server.operation.duration.
func histogram(t *testing.T, reader sdkmetric.Reader) metricdata.Histogram[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			histogram, ok := m.Data.(metricdata.Histogram[float64])
			if ok && sm.Scope.Name == "fastmcp" && m.Name == "mcp.server.operation.duration" && m.Unit == "s" {
				return histogram
			}
		}
	}
	t.Fatalf("no mcp.server.operation.duration in %+v", rm)
	return metricdata.Histogram[float64]{}
}

func setAttrs(set attribute.Set) map[string]any {
	return attrs(set.ToSlice())
}

// The data points of Python FastMCP's tests/server/middleware/test_usage.py.
func TestUsageRecordsTheDurationHistogram(t *testing.T) {
	t.Parallel()
	base := map[string]any{"fastmcp.server.name": "usage-server", "mcp.protocol.version": "2026-07-28"}
	tests := []struct {
		name string
		call func(context.Context, *client.Client) error
		want map[string]any
	}{
		{
			name: "tool call",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.CallTool(ctx, "greet", nameArgs{Name: "x"})
				return err
			},
			want: map[string]any{"mcp.method.name": "tools/call", "gen_ai.tool.name": "greet", "gen_ai.operation.name": "execute_tool"},
		},
		{
			name: "failing tool",
			call: callTool("failing_tool"),
			want: map[string]any{
				"mcp.method.name": "tools/call", "gen_ai.tool.name": "failing_tool", "gen_ai.operation.name": "execute_tool", "error.type": "tool_error",
			},
		},
		{
			name: "unknown tool",
			call: callTool("nonexistent"),
			want: map[string]any{
				"mcp.method.name": "tools/call", "gen_ai.operation.name": "execute_tool", "rpc.status_code": "-32602",
			},
		},
		{
			name: "prompt get",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.GetPrompt(ctx, "greeting", map[string]string{"name": "x"})
				return err
			},
			want: map[string]any{"mcp.method.name": "prompts/get", "gen_ai.prompt.name": "greeting"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reader := sdkmetric.NewManualReader()
			c := fastmcptest.Connect(t, usageServer(t, reader, middleware.UsageOptions{UserID: middleware.UserIDOmit}))
			_ = tt.call(t.Context(), c)

			h := histogram(t, reader)

			want := maps.Clone(base)
			maps.Copy(want, tt.want)
			if len(h.DataPoints) != 1 || h.DataPoints[0].Count != 1 {
				t.Fatalf("data points = %+v, want one with one count", h.DataPoints)
			}
			if got := setAttrs(h.DataPoints[0].Attributes); !maps.Equal(got, want) {
				t.Errorf("attributes = %v, want %v", got, want)
			}
			wantBuckets := []float64{0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}
			if !slices.Equal(h.DataPoints[0].Bounds, wantBuckets) {
				t.Errorf("bounds = %v, want %v", h.DataPoints[0].Bounds, wantBuckets)
			}
		})
	}
}

func TestUsageRecordsTheUserAndTheTransport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode middleware.UserIDMode
		want map[string]any
	}{
		{middleware.UserIDRaw, map[string]any{"enduser.id": "user-1"}},
		{middleware.UserIDHashed, map[string]any{"enduser.pseudo.id": "d94f657ec9b6a8cda7595cc7d5b4f49a"}},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			t.Parallel()
			reader := sdkmetric.NewManualReader()
			s := usageServer(t, reader, middleware.UsageOptions{UserID: tt.mode, UserIDSalt: []byte("secret-salt")},
				fastmcp.WithAuth(&auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"token": {ClientID: "c", Subject: "user-1"}}}))
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)
			c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithHTTPClient(web.Client()), client.WithBearerToken("token")))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "x"}); err != nil {
				t.Fatal(err)
			}

			got := setAttrs(histogram(t, reader).DataPoints[0].Attributes)

			want := map[string]any{
				"mcp.method.name": "tools/call", "gen_ai.tool.name": "greet", "gen_ai.operation.name": "execute_tool",
				"fastmcp.server.name": "usage-server", "mcp.protocol.version": "2026-07-28",
				"network.transport": "tcp", "network.protocol.name": "http", "network.protocol.version": "1.1",
			}
			maps.Copy(want, tt.want)
			if !maps.Equal(got, want) {
				t.Errorf("attributes = %v, want %v", got, want)
			}
		})
	}
}

// The mode does not apply to the recorder, so a bad mode in the
// environment does not stop it.
func TestTheUsageRecorderIgnoresTheMode(t *testing.T) {
	t.Setenv(otel.ModeEnv, "bogus")
	if _, err := otel.NewUsageRecorder(); err != nil {
		t.Fatal(err)
	}
}
