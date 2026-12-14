package otel_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// metaServer returns a server without telemetry whose tool, resource,
// prompt, and tools list write the traceparent of the request's _meta to
// seen.
func metaServer(seen chan<- string) *fastmcp.Server {
	s := fastmcp.New("test-server", fastmcp.WithMiddleware(metaSpy{seen: seen}))
	stock(s)
	skill, err := skills.New("guide", "A guide.", "# Guide\n", nil)
	if err != nil {
		panic(err)
	}
	s.AddSkill(skill)
	return s
}

// metaSpy sends the traceparent of every request's _meta, or "", to seen.
type metaSpy struct {
	fastmcp.BaseMiddleware
	seen chan<- string
}

func (m metaSpy) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method != "server/discover" {
		traceparent, _ := fastmcp.RequestMeta(ctx)["traceparent"].(string)
		m.seen <- traceparent
	}
	return next(ctx, method, req)
}

// The CLIENT spans of Python FastMCP's client tracing tests
// (tests/client/telemetry), and whether each request carries the trace
// context in its _meta: calls, reads, gets, and the skills methods do,
// and the lists do not.
func TestClientSpansMatchPython(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		call   func(context.Context, *client.Client) error
		span   string
		want   map[string]any
		inject bool
	}{
		{
			name: "tool call",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.CallTool(ctx, "greet", nameArgs{Name: "x"})
				return err
			},
			span: "tools/call greet",
			want: map[string]any{
				"mcp.method.name": "tools/call", "fastmcp.component.key": "greet",
				"gen_ai.tool.name": "greet", "gen_ai.operation.name": "execute_tool",
			},
			inject: true,
		},
		{
			name: "resource read",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.ReadResource(ctx, "config://app")
				return err
			},
			span:   "resources/read",
			want:   map[string]any{"mcp.method.name": "resources/read", "fastmcp.component.key": "config://app", "mcp.resource.uri": "config://app"},
			inject: true,
		},
		{
			name: "prompt get",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.GetPrompt(ctx, "greeting", map[string]string{"name": "x"})
				return err
			},
			span:   "prompts/get greeting",
			want:   map[string]any{"mcp.method.name": "prompts/get", "fastmcp.component.key": "greeting", "gen_ai.prompt.name": "greeting"},
			inject: true,
		},
		{
			name: "tools list",
			call: func(ctx context.Context, c *client.Client) error { _, err := c.ListTools(ctx); return err },
			span: "tools/list",
			want: map[string]any{"mcp.method.name": "tools/list", "fastmcp.component.key": ""},
		},
		{
			name:   "skills list",
			call:   func(ctx context.Context, c *client.Client) error { _, err := c.ListSkills(ctx); return err },
			span:   "skills/list",
			want:   map[string]any{"mcp.method.name": "skills/list", "fastmcp.component.key": ""},
			inject: true,
		},
		{
			name: "skill get",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.GetSkill(ctx, "skill://guide/SKILL.md")
				return err
			},
			span:   "skills/get",
			want:   map[string]any{"mcp.method.name": "skills/get", "fastmcp.component.key": "skill://guide/SKILL.md", "mcp.resource.uri": "skill://guide/SKILL.md"},
			inject: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			seen := make(chan string, 8)
			c := fastmcptest.Connect(t, metaServer(seen), client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
			if err := tt.call(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			span := r.named(t, tt.span)

			if got := attrs(span.Attributes); !maps.Equal(got, tt.want) {
				t.Errorf("attributes = %v, want %v", got, tt.want)
			}
			if span.SpanKind != trace.SpanKindClient {
				t.Errorf("kind = %v, want client", span.SpanKind)
			}
			if traceparent := <-seen; (traceparent != "") != tt.inject {
				t.Errorf("traceparent = %q, want one: %t", traceparent, tt.inject)
			}
		})
	}
}

// The status of a client span whose request failed, as Python FastMCP's
// client records it.
func TestClientSpansRecordFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		call        func(context.Context, *client.Client) error
		span        string
		description string
		want        map[string]any
	}{
		{
			name:        "tool error result",
			call:        callTool("failing_tool"),
			span:        "tools/call failing_tool",
			description: "Error calling tool 'failing_tool': Something went wrong",
			want:        map[string]any{"error.type": "tool_error"},
		},
		{
			name: "JSON-RPC error",
			call: func(ctx context.Context, c *client.Client) error {
				_, err := c.ReadResource(ctx, "missing://x")
				return err
			},
			span:        "resources/read",
			description: "Resource not found: 'missing://x'",
			want:        map[string]any{"error.type": "-32602", "rpc.response.status_code": "-32602"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			seen := make(chan string, 8)
			c := fastmcptest.Connect(t, metaServer(seen), client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
			_ = tt.call(t.Context(), c)

			span := r.named(t, tt.span)

			if span.Status.Code != codes.Error || span.Status.Description != tt.description {
				t.Errorf("status = %+v, want error %q", span.Status, tt.description)
			}
			got := attrs(span.Attributes)
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
		})
	}
}

// failing fails every tools/call before sending it, as a broken
// connection would.
func failing(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "tools/call" {
			return nil, errors.New("connection reset")
		}
		return next(ctx, method, req)
	}
}

func TestClientSpansReportAnErrorThatIsNotJSONRPCByItsType(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, metaServer(make(chan string, 8)),
		client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...), failing))
	_, _ = c.CallTool(t.Context(), "greet", nameArgs{Name: "x"})

	span := r.named(t, "tools/call greet")

	if got := attrs(span.Attributes)["error.type"]; got != "*errors.errorString" || span.Status.Description != "connection reset" {
		t.Errorf("error.type = %v, status = %+v, want *errors.errorString and connection reset", got, span.Status)
	}
}

// Under each mode, whether the client records a span and whether it sends
// the trace context of the span current in the call's context.
func TestClientModes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode     otel.Mode
		suppress bool
		spans    int
		inject   bool
	}{
		{otel.ModeNative, false, 2, true},
		{otel.ModeNative, true, 1, true},
		{otel.ModePropagationOnly, false, 1, true},
		{otel.ModeOff, false, 1, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			seen := make(chan string, 8)
			c := fastmcptest.Connect(t, metaServer(seen), client.WithMiddleware(otel.ClientMiddleware(r.options(tt.mode)...)))
			ctx, outer := r.provider.Tracer("app").Start(t.Context(), "app")
			if tt.suppress {
				ctx = otel.Suppress(ctx)
			}
			if _, err := c.CallTool(ctx, "greet", nameArgs{Name: "x"}); err != nil {
				t.Fatal(err)
			}
			outer.End()

			if got := len(r.spans()); got != tt.spans {
				t.Errorf("%d spans %q, want %d", got, names(r.spans()), tt.spans)
			}
			if traceparent := <-seen; (traceparent != "") != tt.inject {
				t.Errorf("traceparent = %q, want one: %t", traceparent, tt.inject)
			}
		})
	}
}

func TestAnUnsampledClientCallRecordsNothing(t *testing.T) {
	t.Parallel()
	r := newRecorder(sdktrace.WithSampler(sdktrace.NeverSample()))
	c := fastmcptest.Connect(t, metaServer(make(chan string, 8)), client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
	_, _ = c.CallTool(t.Context(), "failing_tool", nil)

	if got := names(r.spans()); len(got) != 0 {
		t.Errorf("spans = %q, want none", got)
	}
}
