package fastmcp_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// twinChild serves a tool, a prompt, and a resource named secret, each
// answering with label.
func twinChild(label string, opts ...fastmcp.ComponentOption) *fastmcp.Server {
	s := fastmcp.New(label, withTestStateKey(), quiet())
	toolOpts := make([]fastmcp.ToolOption, len(opts))
	promptOpts := make([]fastmcp.PromptOption, len(opts))
	resourceOpts := make([]fastmcp.ResourceOption, len(opts))
	for i, o := range opts {
		toolOpts[i], promptOpts[i], resourceOpts[i] = o, o, o
	}
	fastmcp.AddTool(s, "secret", func(context.Context, struct{}) (string, error) { return label, nil }, toolOpts...)
	fastmcp.AddPrompt(s, "secret", func(context.Context, topicArgs) (string, error) { return label, nil }, promptOpts...)
	fastmcp.AddResource(s, "data://secret", func(context.Context) (string, error) { return label, nil }, resourceOpts...)
	return s
}

// twinAnswers is what a client gets from the lists and from a call, a
// get, and a read of secret.
func twinAnswers(t *testing.T, s *fastmcp.Server) []string {
	t.Helper()
	cs := connectAs(t, s, "")
	return append(listed(t, cs),
		answer(cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{}})),
		answer(cs.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "secret", Arguments: map[string]string{"topic": "x"}})),
		answer(cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "data://secret"})),
	)
}

// A mounted server's component with the same key as a disabled one
// answers in its place, as Python FastMCP's _shown_twin lets it. One with
// another version does not, so the parent's disabled secret@1.0 leaves
// secret unknown, while the list shows the mounted one, as in Python.
func TestAMountedTwinAnswersForADisabledComponent(t *testing.T) {
	t.Parallel()
	mountedB := func() *fastmcp.Server {
		p := fastmcp.New("parent", withTestStateKey(), quiet())
		p.Mount(twinChild("B"))
		return p
	}
	nothing := fastmcp.New("parent", withTestStateKey(), quiet())
	cases := map[string]struct {
		build func() *fastmcp.Server
		want  *fastmcp.Server
	}{
		"a mounted server's, disabled by the parent": {func() *fastmcp.Server {
			p := fastmcp.New("parent", withTestStateKey(), quiet())
			p.Mount(twinChild("A", internal))
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			return p
		}, mountedB()},
		"the parent's own": {func() *fastmcp.Server {
			p := twinChild("parent", internal)
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			return p
		}, mountedB()},
		"after a mounted server without one": {func() *fastmcp.Server {
			p := twinChild("parent", internal)
			p.Mount(fastmcp.New("empty", withTestStateKey(), quiet()))
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			return p
		}, mountedB()},
		"both at one version": {func() *fastmcp.Server {
			p := fastmcp.New("parent", withTestStateKey(), quiet())
			p.Mount(twinChild("A", internal, fastmcp.Versioned("1.0")))
			p.Mount(twinChild("B", fastmcp.Versioned("1.0")))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			return p
		}, func() *fastmcp.Server {
			p := fastmcp.New("parent", withTestStateKey(), quiet())
			p.Mount(twinChild("B", fastmcp.Versioned("1.0")))
			return p
		}()},
		"added through MCP": {func() *fastmcp.Server {
			p := fastmcp.New("parent", withTestStateKey(), quiet())
			p.MCP().AddTool(&mcp.Tool{Name: "secret", Meta: internalMeta, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
			p.MCP().AddPrompt(&mcp.Prompt{Name: "secret", Meta: internalMeta}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				return &mcp.GetPromptResult{}, nil
			})
			p.MCP().AddResource(&mcp.Resource{URI: "data://secret", Name: "secret", Meta: internalMeta}, readHello)
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			return p
		}, mountedB()},
		"disabled by name": {func() *fastmcp.Server {
			p := twinChild("parent")
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Names: []string{"secret", "data://secret"}})
			return p
		}, nothing},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := twinAnswers(t, c.build()), twinAnswers(t, c.want); !reflect.DeepEqual(got, want) {
				t.Fatalf("got  %q\nwant %q", got, want)
			}
		})
	}
}

func TestATwinWithAnotherVersionDoesNotAnswer(t *testing.T) {
	t.Parallel()
	p := twinChild("parent", internal, fastmcp.Versioned("1.0"))
	p.Mount(twinChild("B"))
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	unknown := twinAnswers(t, fastmcp.New("parent", withTestStateKey(), quiet()))

	got := twinAnswers(t, p)

	want := append([]string{"tool secret", "resource data://secret", "prompt secret"}, unknown...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// A call that reaches a twin is checked against the twin's input schema,
// as any call of a provider's tool is.
func TestACallATwinAnswersIsCheckedAgainstTheTwin(t *testing.T) {
	t.Parallel()
	p := twinChild("parent", internal)
	p.Mount(twinChild("B"))
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	b := fastmcp.New("parent", withTestStateKey(), quiet())
	b.Mount(twinChild("B"))
	call := func(s *fastmcp.Server) string {
		return answer(connectAs(t, s, "").CallTool(t.Context(), &mcp.CallToolParams{Name: "secret", Arguments: map[string]any{"extra": 1}}))
	}

	if got, want := call(p), call(b); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
