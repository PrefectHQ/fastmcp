package otel_test

import (
	"maps"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// The spans of Python FastMCP's server tracing tests
// (tests/server/telemetry/test_server_tracing.py and test_list_tracing.py),
// for the same requests over the wire.
func TestServerSpansMatchPython(t *testing.T) {
	t.Parallel()
	base := map[string]any{
		"fastmcp.span.seam":    true,
		"fastmcp.server.name":  "test-server",
		"mcp.protocol.version": "2026-07-28",
	}
	tests := []struct {
		name string
		call func(*client.Client) error
		span string
		want map[string]any
	}{
		{
			name: "tool call",
			call: func(c *client.Client) error {
				_, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"})
				return err
			},
			span: "tools/call greet",
			want: map[string]any{
				"mcp.method.name":        "tools/call",
				"fastmcp.component.type": "tool",
				"fastmcp.component.key":  "tool:greet@",
				"fastmcp.provider.type":  "LocalProvider",
				"gen_ai.tool.name":       "greet",
				"gen_ai.operation.name":  "execute_tool",
			},
		},
		{
			name: "resource read",
			call: func(c *client.Client) error { _, err := c.ReadResource(t.Context(), "config://app"); return err },
			span: "resources/read",
			want: map[string]any{
				"mcp.method.name":        "resources/read",
				"fastmcp.component.type": "resource",
				"fastmcp.component.key":  "resource:config://app@",
				"fastmcp.provider.type":  "LocalProvider",
				"mcp.resource.uri":       "config://app",
			},
		},
		{
			name: "template read",
			call: func(c *client.Client) error { _, err := c.ReadResource(t.Context(), "users://123/profile"); return err },
			span: "resources/read",
			want: map[string]any{
				"mcp.method.name":        "resources/read",
				"fastmcp.component.type": "resource_template",
				"fastmcp.component.key":  "template:users://{user_id}/profile@",
				"fastmcp.provider.type":  "LocalProvider",
				"mcp.resource.uri":       "users://123/profile",
			},
		},
		{
			name: "prompt get",
			call: func(c *client.Client) error {
				_, err := c.GetPrompt(t.Context(), "greeting", map[string]string{"name": "World"})
				return err
			},
			span: "prompts/get greeting",
			want: map[string]any{
				"mcp.method.name":        "prompts/get",
				"fastmcp.component.type": "prompt",
				"fastmcp.component.key":  "prompt:greeting@",
				"fastmcp.provider.type":  "LocalProvider",
				"gen_ai.prompt.name":     "greeting",
			},
		},
		{
			name: "tools list",
			call: func(c *client.Client) error { _, err := c.ListTools(t.Context()); return err },
			span: "tools/list",
			want: map[string]any{"mcp.method.name": "tools/list", "fastmcp.component.type": "tool", "fastmcp.component.key": ""},
		},
		{
			name: "resources list",
			call: func(c *client.Client) error { _, err := c.ListResources(t.Context()); return err },
			span: "resources/list",
			want: map[string]any{"mcp.method.name": "resources/list", "fastmcp.component.type": "resource", "fastmcp.component.key": ""},
		},
		{
			name: "templates list",
			call: func(c *client.Client) error { _, err := c.ListResourceTemplates(t.Context()); return err },
			span: "resources/templates/list",
			want: map[string]any{
				"mcp.method.name": "resources/templates/list", "fastmcp.component.type": "resource_template", "fastmcp.component.key": "",
			},
		},
		{
			name: "prompts list",
			call: func(c *client.Client) error { _, err := c.ListPrompts(t.Context()); return err },
			span: "prompts/list",
			want: map[string]any{"mcp.method.name": "prompts/list", "fastmcp.component.type": "prompt", "fastmcp.component.key": ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			c := fastmcptest.Connect(t, newServer(r))
			if err := tt.call(c); err != nil {
				t.Fatal(err)
			}

			span := r.named(t, tt.span)

			want := maps.Clone(base)
			maps.Copy(want, tt.want)
			got := attrs(span.Attributes)
			if _, ok := got["jsonrpc.request.id"]; !ok {
				t.Error("no jsonrpc.request.id")
			}
			if rest := withoutRequestID(got); !maps.Equal(rest, want) {
				t.Errorf("attributes = %v, want %v", rest, want)
			}
			if span.SpanKind != trace.SpanKindServer {
				t.Errorf("kind = %v, want server", span.SpanKind)
			}
			if span.Status.Code != codes.Unset {
				t.Errorf("status = %v, want unset", span.Status)
			}
			if span.InstrumentationScope.Name != "fastmcp" || span.InstrumentationScope.Version != "" {
				t.Errorf("scope = %+v, want fastmcp with no version", span.InstrumentationScope)
			}
		})
	}
}

func TestEachRequestGetsOneServerSpanNamedAfterItsMethod(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, newServer(r))
	if _, err := c.CallTool(t.Context(), "greet", nameArgs{Name: "World"}); err != nil {
		t.Fatal(err)
	}

	got := names(r.spans())

	want := []string{"server/discover", "tools/call greet"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("spans = %q, want %q", got, want)
	}
}
