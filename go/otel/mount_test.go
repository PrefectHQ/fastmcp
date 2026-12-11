package otel_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/otel"
)

// childServer returns a server named child-server, without telemetry of
// its own, with the components of Python FastMCP's provider tracing tests.
func childServer() *fastmcp.Server {
	child := fastmcp.New("child-server")
	fastmcp.AddTool(child, "child_tool", func(context.Context, struct{}) (string, error) { return "child result", nil })
	fastmcp.AddTool(child, "child_failure", func(context.Context, struct{}) (string, error) { return "", errors.New("child broke") })
	fastmcp.AddResource(child, "data://config", func(context.Context) (string, error) { return "config data", nil })
	fastmcp.AddResourceTemplate(child, "data://users/{id}", func(context.Context, struct {
		ID string `json:"id"`
	},
	) (string, error) {
		return "a user", nil
	})
	fastmcp.AddPrompt(child, "child_prompt", func(context.Context, struct{}) (string, error) { return "Hello from child!", nil })
	return child
}

// The spans of Python FastMCP's TestFastMCPProviderTracing and
// TestProviderSpanHierarchy: the parent's SERVER span, a delegate span
// under it, and the mounted server's INTERNAL span under that.
func TestAMountedServersComponentGetsADelegateSpan(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		call     func(context.Context, *client.Client) error
		outer    string
		delegate string
		inner    string
		method   string
	}{
		{"tool", callTool("child_child_tool"), "tools/call child_child_tool", "delegate child_tool", "tools/call child_tool", "tools/call"},
		{
			"resource",
			func(ctx context.Context, c *client.Client) error {
				_, err := c.ReadResource(ctx, "data://child/config")
				return err
			},
			"resources/read", "delegate data://config", "resources/read", "resources/read",
		},
		{
			"prompt",
			func(ctx context.Context, c *client.Client) error {
				_, err := c.GetPrompt(ctx, "child_child_prompt", nil)
				return err
			},
			"prompts/get child_child_prompt", "delegate child_prompt", "prompts/get child_prompt", "prompts/get",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			parent := newServerAs("parent-server", r, otel.ModeNative)
			parent.Mount(childServer(), fastmcp.WithNamespace("child"))
			c := fastmcptest.Connect(t, parent)
			if err := tt.call(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			var outer, inner trace.SpanContext
			var innerParent trace.SpanContext
			var innerServer any
			for _, s := range r.spans() {
				if s.Name == tt.outer && s.SpanKind == trace.SpanKindServer {
					outer = s.SpanContext
				}
				if s.Name == tt.inner && s.SpanKind == trace.SpanKindInternal {
					inner, innerParent = s.SpanContext, s.Parent
					innerServer = attrs(s.Attributes)["fastmcp.server.name"]
				}
			}
			delegate := r.named(t, tt.delegate)

			want := map[string]any{"fastmcp.provider.type": "FastMCPProvider", "fastmcp.component.key": tt.delegate[len("delegate "):], "mcp.method.name": tt.method}
			if got := attrs(delegate.Attributes); !maps.Equal(got, want) {
				t.Errorf("delegate attributes = %v, want %v", got, want)
			}
			if !outer.IsValid() || delegate.Parent.SpanID() != outer.SpanID() {
				t.Errorf("delegate's parent = %v, want the parent's span %v", delegate.Parent, outer)
			}
			if !inner.IsValid() || innerParent.SpanID() != delegate.SpanContext.SpanID() || innerServer != "child-server" {
				t.Errorf("inner span %v of %v has parent %v, want the delegate span", inner, innerServer, innerParent)
			}
		})
	}
}

// The provider attributes of Python's FastMCPProvider components: the
// parent's span names the mounted server's own name or URI for the
// component, and the mounted server's span reports it as local.
func TestAMountedComponentsSpansNameItsProvider(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		call   func(context.Context, *client.Client) error
		outer  string
		inner  string
		origin map[string]any
	}{
		{
			"tool", callTool("child_child_tool"), "tools/call child_child_tool", "tools/call child_tool",
			map[string]any{"fastmcp.delegate.original_name": "child_tool"},
		},
		{
			"resource",
			func(ctx context.Context, c *client.Client) error {
				_, err := c.ReadResource(ctx, "data://child/config")
				return err
			},
			"resources/read", "resources/read",
			map[string]any{"fastmcp.delegate.original_uri": "data://config"},
		},
		{
			"template",
			func(ctx context.Context, c *client.Client) error {
				_, err := c.ReadResource(ctx, "data://child/users/7")
				return err
			},
			"resources/read", "resources/read",
			map[string]any{"fastmcp.delegate.original_uri_template": "data://users/{id}"},
		},
		{
			"prompt",
			func(ctx context.Context, c *client.Client) error {
				_, err := c.GetPrompt(ctx, "child_child_prompt", nil)
				return err
			},
			"prompts/get child_child_prompt", "prompts/get child_prompt",
			map[string]any{"fastmcp.delegate.original_name": "child_prompt"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRecorder()
			parent := newServerAs("parent-server", r, otel.ModeNative)
			parent.Mount(childServer(), fastmcp.WithNamespace("child"))
			c := fastmcptest.Connect(t, parent)
			if err := tt.call(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			provided := map[trace.SpanKind]map[string]any{}
			for _, s := range r.spans() {
				if s.Name == tt.outer && s.SpanKind == trace.SpanKindServer || s.Name == tt.inner && s.SpanKind == trace.SpanKindInternal {
					a := attrs(s.Attributes)
					provided[s.SpanKind] = map[string]any{"fastmcp.provider.type": a["fastmcp.provider.type"]}
					for key := range tt.origin {
						if v, ok := a[key]; ok {
							provided[s.SpanKind][key] = v
						}
					}
				}
			}

			outer := map[string]any{"fastmcp.provider.type": "FastMCPProvider"}
			maps.Copy(outer, tt.origin)
			if got := provided[trace.SpanKindServer]; !maps.Equal(got, outer) {
				t.Errorf("parent's span = %v, want %v", got, outer)
			}
			if got, want := provided[trace.SpanKindInternal], map[string]any{"fastmcp.provider.type": "LocalProvider"}; !maps.Equal(got, want) {
				t.Errorf("mounted server's span = %v, want %v", got, want)
			}
		})
	}
}

func TestAMountedServerThatFailsRecordsTheFailureOnEachSpan(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	parent := newServerAs("parent-server", r, otel.ModeNative)
	parent.Mount(childServer())
	c := fastmcptest.Connect(t, parent)
	_, _ = c.CallTool(t.Context(), "child_failure", nil)

	for _, name := range []string{"delegate child_failure", "tools/call child_failure"} {
		for _, s := range r.spans() {
			if s.Name != name {
				continue
			}
			if got := attrs(s.Attributes)["error.type"]; got != "tool_error" || s.Status.Code != codes.Error {
				t.Errorf("%s %v: error.type = %v, status = %v, want tool_error and error", name, s.SpanKind, got, s.Status)
			}
		}
	}
}

func TestOnlyTheMountedServerThatServesAComponentGetsSpans(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	parent := newServerAs("parent-server", r, otel.ModeNative)
	other := fastmcp.New("other")
	fastmcp.AddTool(other, "other_tool", func(context.Context, struct{}) (string, error) { return "other", nil })
	parent.Mount(other)
	parent.Mount(childServer())
	c := fastmcptest.Connect(t, parent)
	if _, err := c.CallTool(t.Context(), "child_tool", nil); err != nil {
		t.Fatal(err)
	}

	want := []string{"server/discover", "tools/call child_tool", "delegate child_tool", "tools/call child_tool"}
	got := names(r.spans())
	if len(got) != len(want) {
		t.Errorf("spans = %q, want %q", got, want)
	}
}

// A mounted server with telemetry of its own, under a parent without
// any, records its route in a SERVER span of its own, whose parent is the
// trace context the client sent.
func TestAMountedServersOwnTelemetryOpensAServerSpan(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	parent := fastmcp.New("parent-server")
	child := newServerAs("child-server", r, otel.ModeNative)
	parent.Mount(child)
	c := fastmcptest.Connect(t, parent, client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
	_, _ = c.CallTool(t.Context(), "failing_tool", nil)

	var clientID trace.SpanID
	for _, s := range r.spans() {
		if s.SpanKind == trace.SpanKindClient {
			clientID = s.SpanContext.SpanID()
		}
	}
	server := r.spans()[0]
	for _, s := range r.spans() {
		if s.SpanKind == trace.SpanKindServer {
			server = s
		}
	}

	if server.Name != "tools/call failing_tool" || server.Parent.SpanID() != clientID {
		t.Errorf("server span %q has parent %v, want tools/call failing_tool under the client span", server.Name, server.Parent)
	}
	if got := attrs(server.Attributes)["error.type"]; got != "tool_error" {
		t.Errorf("error.type = %v, want tool_error", got)
	}
}

func TestAMountedServersListGetsAnInternalSpan(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	parent := newServerAs("parent-server", r, otel.ModeNative)
	parent.Mount(childServer())
	c := fastmcptest.Connect(t, parent)
	if _, err := c.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}

	var inner []string
	for _, s := range r.spans() {
		if s.Name == "tools/list" && s.SpanKind == trace.SpanKindInternal {
			name, _ := attrs(s.Attributes)["fastmcp.server.name"].(string)
			inner = append(inner, name)
		}
	}

	if len(inner) != 1 || inner[0] != "child-server" {
		t.Errorf("internal tools/list spans for %q, want one for child-server", inner)
	}
}

func TestAnUnsampledMountedServerRecordsNothing(t *testing.T) {
	t.Parallel()
	r := newRecorder(sdktrace.WithSampler(sdktrace.NeverSample()))
	parent := fastmcp.New("parent-server")
	parent.Mount(newServerAs("child-server", r, otel.ModeNative))
	c := fastmcptest.Connect(t, parent, client.WithMiddleware(otel.ClientMiddleware(r.options(otel.ModeNative)...)))
	_, _ = c.CallTool(t.Context(), "failing_tool", nil)

	if got := names(r.spans()); len(got) != 0 {
		t.Errorf("spans = %q, want none", got)
	}
}
