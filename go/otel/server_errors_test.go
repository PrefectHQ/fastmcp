package otel_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// refusingMiddleware fails every tools/call before it reaches the tool.
type refusingMiddleware struct {
	fastmcp.BaseMiddleware
	err error
}

func (m refusingMiddleware) OnCallTool(context.Context, *mcp.CallToolRequest, fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return nil, m.err
}

// A failed span's status, error attributes, and exception event, for the
// failures of Python FastMCP's tracing tests over the wire.
func TestFailedSpans(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		opts        []fastmcp.ServerOption
		call        func(context.Context, *client.Client) error
		span        string
		status      codes.Code
		description string
		want        map[string]any
	}{
		{
			name:        "failing tool",
			call:        callTool("failing_tool"),
			span:        "tools/call failing_tool",
			status:      codes.Error,
			description: "Error calling tool 'failing_tool': Something went wrong",
			want:        map[string]any{"error.type": "tool_error"},
		},
		{
			name:        "failing tool, masked",
			opts:        []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
			call:        callTool("failing_tool"),
			span:        "tools/call failing_tool",
			status:      codes.Error,
			description: "Error calling tool 'failing_tool'",
			want:        map[string]any{"error.type": "tool_error"},
		},
		{
			name:        "unknown tool",
			call:        callTool("nonexistent"),
			span:        "tools/call nonexistent",
			status:      codes.Error,
			description: `unknown tool "nonexistent"`,
			want:        map[string]any{"error.type": "-32602", "rpc.response.status_code": "-32602", "fastmcp.component.key": "nonexistent"},
		},
		{
			name: "unknown resource",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.ReadResource(ctx, "missing://x")
				return err
			},
			span:        "resources/read",
			status:      codes.Error,
			description: "Resource not found: 'missing://x'",
			want:        map[string]any{"error.type": "-32602", "rpc.response.status_code": "-32602", "fastmcp.component.key": "missing://x"},
		},
		{
			name:        "middleware failure before the tool",
			opts:        []fastmcp.ServerOption{fastmcp.WithMiddleware(refusingMiddleware{err: errors.New("rejected before handler")})},
			call:        callTool("greet"),
			span:        "tools/call",
			status:      codes.Error,
			description: "rejected before handler",
			want:        map[string]any{"error.type": "-32603", "rpc.response.status_code": "-32603"},
		},
		{
			name:        "middleware failure before the tool, masked",
			opts:        []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails(), fastmcp.WithMiddleware(refusingMiddleware{err: errors.New("secret detail")})},
			call:        callTool("greet"),
			span:        "tools/call",
			status:      codes.Error,
			description: "Internal server error",
			want:        map[string]any{"error.type": "-32603", "rpc.response.status_code": "-32603"},
		},
		{
			// Python's seam span records the ToolError a middleware
			// raises, as any exception below it.
			name:        "tool error from middleware",
			opts:        []fastmcp.ServerOption{fastmcp.WithMiddleware(refusingMiddleware{err: fastmcp.Errorf("rejected before handler")})},
			call:        callTool("greet"),
			span:        "tools/call",
			status:      codes.Error,
			description: "rejected before handler",
			want:        map[string]any{"error.type": "tool_error"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			c := fastmcptest.Connect(t, newServer(r, tt.opts...))
			_ = tt.call(t.Context(), c)

			span := r.named(t, tt.span)

			if span.Status.Code != tt.status || span.Status.Description != tt.description {
				t.Errorf("status = %+v, want %v %q", span.Status, tt.status, tt.description)
			}
			got := attrs(span.Attributes)
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
			if _, has := got["error.type"]; has != (tt.status == codes.Error) {
				t.Errorf("error.type present = %t, want %t", has, tt.status == codes.Error)
			}
			wantEvents := 0
			if tt.status == codes.Error {
				wantEvents = 1
			}
			if len(span.Events) != wantEvents {
				t.Errorf("events = %v, want %d exception event", eventNames(span), wantEvents)
			}
		})
	}
}

func callTool(name string) func(context.Context, *client.Client) error {
	return func(ctx context.Context, c *client.Client) error {
		_, err := c.CallTool(ctx, name, nil)
		return err
	}
}

func TestExceptionEventCarriesTheErrorTypeAndTheClientsMessage(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, newServer(r))
	_, _ = c.CallTool(t.Context(), "failing_tool", nil)

	span := r.named(t, "tools/call failing_tool")

	want := map[string]any{"exception.type": "tool_error", "exception.message": "Error calling tool 'failing_tool': Something went wrong"}
	if got := attrs(span.Events[0].Attributes); span.Events[0].Name != "exception" || !maps.Equal(got, want) {
		t.Errorf("event %q = %v, want exception %v", span.Events[0].Name, got, want)
	}
}
