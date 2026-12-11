package otel

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// The metric Python FastMCP's UsageMiddleware records, and the bucket
// boundaries the MCP semantic conventions recommend for it.
const durationMetric = "mcp.server.operation.duration"

var durationBuckets = []float64{0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60, 120, 300}

// A UsageRecorder records each [middleware.Usage] on the
// mcp.server.operation.duration histogram, in seconds, as Python
// FastMCP's UsageMiddleware does. Pass it as
// [middleware.UsageOptions.Recorder].
//
// Each data point has mcp.method.name; gen_ai.tool.name or
// gen_ai.prompt.name when the component exists; gen_ai.operation.name
// execute_tool on a tool call; error.type and rpc.status_code when the
// call failed; mcp.protocol.version and the network.* attributes of the
// transport; fastmcp.server.name; and enduser.pseudo.id or enduser.id
// for an authenticated user.
type UsageRecorder struct {
	duration metric.Float64Histogram
}

var _ middleware.UsageRecorder = (*UsageRecorder)(nil)

// NewUsageRecorder returns a UsageRecorder configured by opts. Only
// [WithMeterProvider] applies to it; the recorder has no [Mode], so it
// never reads [ModeEnv]. It returns the error of the meter
// provider when the histogram cannot be created.
func NewUsageRecorder(opts ...Option) (*UsageRecorder, error) {
	c := newConfig(opts)
	duration, err := c.meters.Meter(ScopeName).Float64Histogram(durationMetric,
		metric.WithUnit("s"),
		metric.WithDescription("MCP request duration as observed by the usage middleware."),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	if err != nil {
		return nil, err
	}
	return &UsageRecorder{duration: duration}, nil
}

// RecordUsage records u.
func (r *UsageRecorder) RecordUsage(ctx context.Context, u middleware.Usage) {
	attrs := make([]attribute.KeyValue, 0, 12)
	attrs = append(attrs, keyMethod.String(u.Method))
	nameKey := keyPromptName
	if u.Method == "tools/call" {
		nameKey = keyToolName
		attrs = append(attrs, keyOperationName.String(operationExecuteTool))
	}
	if u.Name != "" {
		attrs = append(attrs, nameKey.String(u.Name))
	}
	if version := fastmcp.ProtocolVersion(ctx); version != "" {
		attrs = append(attrs, keyProtocolVersion.String(version))
	}
	attrs = networkAttributes(ctx, attrs)
	if s, ok := fastmcp.ServerFrom(ctx); ok {
		attrs = append(attrs, keyServerName.String(s.Name()))
	}
	switch {
	case u.User == "":
	case u.UserHashed:
		attrs = append(attrs, keyUserPseudoID.String(u.User))
	default:
		attrs = append(attrs, keyUserID.String(u.User))
	}
	if u.ErrorType != "" {
		attrs = append(attrs, keyErrorType.String(u.ErrorType))
	}
	if u.StatusCode != "" {
		attrs = append(attrs, keyRPCStatus.String(u.StatusCode))
	}
	r.duration.Record(ctx, u.Duration.Seconds(), metric.WithAttributes(attrs...))
}
