package otel

import (
	"context"
	"maps"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// The _meta keys that carry trace context, Python FastMCP's
// TRACE_PARENT_KEY and TRACE_STATE_KEY.
const (
	metaTraceParent = "traceparent"
	metaTraceState  = "tracestate"
)

// traceContext is the W3C Trace Context format, the only one _meta
// carries. Python FastMCP copies only these two keys in and out of the
// global propagator, so any other format it is configured with does not
// reach _meta either.
var traceContext propagation.TraceContext

// metaCarrier reads and writes the trace context keys of a _meta map.
type metaCarrier map[string]any

func (c metaCarrier) Get(key string) string {
	s, _ := c[key].(string)
	return s
}

func (c metaCarrier) Set(key, value string) { c[key] = value }

func (c metaCarrier) Keys() []string { return []string{metaTraceParent, metaTraceState} }

// extractMeta returns ctx with the remote span the request's _meta names
// as its parent, and whether _meta named a valid one. The rest of ctx,
// such as baggage and Suppress, is kept.
func extractMeta(ctx context.Context, meta map[string]any) (context.Context, bool) {
	if _, ok := meta[metaTraceParent].(string); !ok {
		return ctx, false
	}
	extracted := traceContext.Extract(ctx, metaCarrier(meta))
	sc := trace.SpanContextFromContext(extracted)
	if !sc.IsValid() || !sc.IsRemote() {
		return ctx, false
	}
	return extracted, true
}

// injectMeta sets traceparent and tracestate in the _meta of params from
// the span in ctx. It copies the map, because the caller's params may
// share it, and changes nothing when ctx has no valid span.
func injectMeta(ctx context.Context, params mcp.Params) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return
	}
	m := maps.Clone(params.GetMeta())
	if m == nil {
		m = map[string]any{}
	}
	traceContext.Inject(ctx, metaCarrier(m))
	params.SetMeta(m)
}
