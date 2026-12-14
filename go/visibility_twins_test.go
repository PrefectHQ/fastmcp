package fastmcp_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// twinChild serves a tool, prompt, resource and template named secret, each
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
	fastmcp.AddResourceTemplate(s, "secret://{id}", func(context.Context, idParams) (string, error) { return label, nil }, resourceOpts...)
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
		answer(cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1"})),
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
			p.MCP().AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "secret://{id}", Name: "secret", Meta: internalMeta}, readHello)
			p.MCP().AddResource(&mcp.Resource{URI: "data://secret", Name: "secret", Meta: internalMeta}, readHello)
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			return p
		}, mountedB()},
		"disabled by name": {func() *fastmcp.Server {
			p := twinChild("parent")
			p.Mount(twinChild("B"))
			p.Disable(fastmcp.Match{Names: []string{"secret", "data://secret", "secret://{id}"}})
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

	want := append([]string{"tool secret", "resource data://secret", "template secret://{id}", "prompt secret"}, unknown...)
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

func TestAVersionedTemplateCanHaveAMountedTwin(t *testing.T) {
	t.Parallel()
	p := fastmcp.New("parent", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, internal, fastmcp.Versioned("1.0"))
	p.Mount(twinChild("B", fastmcp.Versioned("1.0")))
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	got, err := connectAs(t, p, "").ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1"})
	if err != nil || got.Contents[0].Text != "B" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestADisabledTemplateDoesNotCompleteItsMountedTwin(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]fastmcp.ResourceOption{
		"unversioned": nil,
		"versioned":   {fastmcp.Versioned("1.0")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := fastmcp.New("parent", withTestStateKey(), quiet())
			local := append([]fastmcp.ResourceOption{internal, fastmcp.Complete("id", startsWith("private"))}, opts...)
			fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, local...)
			child := fastmcp.New("child", withTestStateKey(), quiet())
			fastmcp.AddResourceTemplate(child, "secret://{id}", helloTemplate, opts...)
			p.Mount(child)
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			got, err := complete(t, p, templateRef("secret://{id}"), "id", "", nil)
			if err != nil || len(got.Completion.Values) != 0 {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}

func TestATemplateTwinCannotReplaceAnAuthDenial(t *testing.T) {
	t.Parallel()
	p := fastmcp.New("parent", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, internal, needsAdmin)
	p.Mount(twinChild("B"))
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	cs := connectAs(t, p, "read")
	_, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1"})
	if err == nil {
		t.Fatal("a mount answered despite a component auth denial")
	}
}

func TestAFixedResourceCannotStandInForADisabledTemplate(t *testing.T) {
	t.Parallel()
	p := fastmcp.New("parent", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, internal)
	child := twinChild("B")
	fastmcp.AddResource(child, "secret://1", helloResource)
	p.Mount(child)
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	_, err := connectAs(t, p, "").ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1"})
	if err == nil {
		t.Fatal("a fixed resource answered in place of a template")
	}
}

func TestCompletionUsesTheEnabledTemplateVersion(t *testing.T) {
	t.Parallel()
	p := fastmcp.New("parent", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, fastmcp.Versioned("1"), fastmcp.Complete("id", startsWith("public")))
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, fastmcp.Versioned("2"), internal, fastmcp.Complete("id", startsWith("private")))
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	got, err := complete(t, p, templateRef("secret://{id}"), "id", "", nil)
	if err != nil || !reflect.DeepEqual(got.Completion.Values, []string{"public"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestAReadWithAVersionUsesTheCorrespondingTemplateTwin(t *testing.T) {
	t.Parallel()
	p := fastmcp.New("parent", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, internal, fastmcp.Versioned("1"))
	child := twinChild("one", fastmcp.Versioned("1"))
	fastmcp.AddResourceTemplate(child, "secret://{id}", helloTemplate, fastmcp.Versioned("2"))
	p.Mount(child)
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	got, err := connectAs(t, p, "").ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1", Meta: versionMeta("1")})
	if err != nil || got.Contents[0].Text != "one" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestOverlappingTemplatesDoNotSubstituteForATwin(t *testing.T) {
	t.Parallel()
	p := fastmcp.New("parent", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(p, "secret://{id}", helloTemplate, internal)
	child := fastmcp.New("child", withTestStateKey(), quiet())
	fastmcp.AddResourceTemplate(child, "secret://{z}", func(context.Context, struct {
		Z string `json:"z"`
	},
	) (string, error) {
		return "wrong", nil
	})
	fastmcp.AddResourceTemplate(child, "secret://{id}", helloTemplate)
	p.Mount(child)
	p.Disable(fastmcp.Match{Tags: []string{"internal"}})
	_, err := connectAs(t, p, "").ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "secret://1"})
	if err == nil {
		t.Fatal("an overlapping template answered in place of the twin")
	}
}

func TestTemplateTwinNotificationsFollowReads(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]fastmcp.ComponentOption{
		"local":     nil,
		"versioned": {fastmcp.Versioned("1")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := twinChild("parent", append([]fastmcp.ComponentOption{internal}, opts...)...)
			p.Mount(twinChild("child", opts...))
			p.Disable(fastmcp.Match{Tags: []string{"internal"}})
			sent := sentUpdates(p)
			subscribeAs(t, p, "read", "secret://1")
			if err := p.NotifyResourceUpdated(t.Context(), "secret://1"); err != nil {
				t.Fatal(err)
			}
			if got := sent(); !reflect.DeepEqual(got, []string{"secret://1"}) {
				t.Fatalf("got %v", got)
			}
		})
	}
}
