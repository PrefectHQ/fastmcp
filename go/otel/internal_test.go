package otel

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
)

func TestFirstTextIsEmptyWithoutATextBlockFirst(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content []mcp.Content
		want    string
	}{
		{"no content", nil, ""},
		{"image first", []mcp.Content{&mcp.ImageContent{MIMEType: "image/png"}, &mcp.TextContent{Text: "later"}}, ""},
		{"text first", []mcp.Content{&mcp.TextContent{Text: "first"}}, "first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := firstText(&mcp.CallToolResult{Content: tt.content}); got != tt.want {
				t.Errorf("firstText = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMetaCarrierHasTheTraceContextKeys(t *testing.T) {
	t.Parallel()
	if got := (metaCarrier{}).Keys(); !slices.Equal(got, []string{"traceparent", "tracestate"}) {
		t.Errorf("Keys = %q", got)
	}
}

func TestExtractMetaIgnoresAnInvalidTraceparent(t *testing.T) {
	t.Parallel()
	tests := []map[string]any{
		nil,
		{"traceparent": 42},
		{"traceparent": "00-not-a-trace-01"},
		{"traceparent": "00-00000000000000000000000000000000-0000000000000000-01"},
	}
	for _, meta := range tests {
		if _, ok := extractMeta(context.Background(), meta); ok {
			t.Errorf("extractMeta(%v) found a parent", meta)
		}
	}
}

var sampled = trace.NewSpanContext(trace.SpanContextConfig{
	TraceID:    trace.TraceID{1},
	SpanID:     trace.SpanID{2},
	TraceFlags: trace.FlagsSampled,
})

func TestInjectMeta(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ctx  context.Context
		want map[string]any
	}{
		{"no span", context.Background(), nil},
		{"a span", trace.ContextWithSpanContext(context.Background(), sampled), map[string]any{
			"traceparent": "00-01000000000000000000000000000000-0200000000000000-01",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			params := &mcp.CallToolParams{}
			injectMeta(tt.ctx, params)
			if got := params.GetMeta(); len(got) != len(tt.want) || got["traceparent"] != tt.want["traceparent"] {
				t.Errorf("_meta = %v, want %v", got, tt.want)
			}
		})
	}
}

// brokenMeter is a meter whose histograms cannot be created.
type brokenMeter struct{ noop.Meter }

func (brokenMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return nil, errors.New("no histograms here")
}

type brokenMeters struct{ noop.MeterProvider }

func (brokenMeters) Meter(string, ...metric.MeterOption) metric.Meter { return brokenMeter{} }

func TestNewUsageRecorderReturnsTheMetersError(t *testing.T) {
	t.Parallel()
	if _, err := NewUsageRecorder(WithMeterProvider(brokenMeters{})); err == nil {
		t.Error("NewUsageRecorder returned no error")
	}
}

func TestMetaOfARequestWithoutParamsIsNil(t *testing.T) {
	t.Parallel()
	if got := metaOf(&mcp.ListToolsRequest{}); got != nil {
		t.Errorf("metaOf = %v, want nil", got)
	}
}
