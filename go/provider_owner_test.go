package fastmcp_test

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// skilledProvider is a fixedProvider that is a SkillSource too, which a
// namespace or rename wraps differently.
type skilledProvider struct{ fixedProvider }

func (skilledProvider) Skills(context.Context) (map[string]*skills.Skill, error) { return nil, nil }

type probeArgs struct {
	Name string `json:"name"`
}

// addProbe adds the tool "probe", which answers with the name of the
// provider that serves the tool it is given and the provider's name for
// it, or "none", and then the mounted server that serves it and that
// server's name for it.
func addProbe(s *fastmcp.Server) {
	fastmcp.AddTool(s, "probe", func(ctx context.Context, a probeArgs) (string, error) {
		owner := "none"
		if p, tool, ok := fastmcp.ToolProvider(ctx, a.Name); ok {
			owner = providerName(p) + " " + tool
		}
		s, _ := fastmcp.ServerFrom(ctx)
		if child, tool, ok := s.MountedTool(ctx, a.Name); ok {
			owner += ", mounted " + child.Name() + " " + tool
		}
		return owner, nil
	})
}

func providerName(p fastmcp.Provider) string {
	switch p := p.(type) {
	case fixedProvider:
		return p.name
	case skilledProvider:
		return p.name
	case *sparseProvider:
		return "sparse"
	}
	return "?"
}

func ownerServer() *fastmcp.Server {
	s := fastmcp.New("parent", quiet())
	addProbe(s)
	fastmcp.AddTool(s, "v", func(context.Context, struct{}) (string, error) { return "", nil }, fastmcp.Versioned("1"))
	s.AddProvider(fixedProvider{name: "plain", tools: []string{"a"}})
	s.AddProvider(fixedProvider{name: "spaced", tools: []string{"a"}}, fastmcp.WithNamespace("n"))
	s.AddProvider(skilledProvider{fixedProvider{name: "skilled", tools: []string{"a"}}}, fastmcp.WithNamespace("k"))
	s.AddProvider(fixedProvider{name: "renamed", tools: []string{"b", "c"}}, fastmcp.WithToolNames(map[string]string{"b": "bee"}))
	child := fastmcp.New("child", quiet())
	fastmcp.AddTool(child, "own", func(context.Context, struct{}) (string, error) { return "", nil })
	child.AddProvider(fixedProvider{name: "deep", tools: []string{"a"}}, fastmcp.WithNamespace("d"))
	s.Mount(child, fastmcp.WithNamespace("m"))
	s.AddProvider(fixedProvider{name: "hidden", tools: []string{"hid"}})
	s.Disable(fastmcp.Match{Names: []string{"hid"}})
	s.AddProvider(&sparseProvider{})
	return s
}

// sparseProvider is a provider whose list has a gap, a nil tool, before
// its tool "z".
type sparseProvider struct{ fastmcp.BaseProvider }

func (*sparseProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{nil, {Name: "z", InputSchema: map[string]any{"type": "object"}}}, nil
}

func TestToolProviderFindsTheProviderThatServesATool(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, ownerServer())
	cases := map[string]string{
		"a":       "plain a",
		"n_a":     "spaced a",
		"k_a":     "skilled a",
		"bee":     "renamed b",
		"c":       "renamed c",
		"m_d_a":   "deep a, mounted child d_a",
		"m_own":   "none, mounted child own",
		"probe":   "none",
		"v":       "none",
		"nowhere": "none",
		"hid":     "none",
		"z":       "sparse z",
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := c.CallTool(t.Context(), "probe", probeArgs{name})
			if err != nil {
				t.Fatal(err)
			}
			got, _ := res.Content[0].(*mcp.TextContent)
			if got == nil || got.Text != want {
				t.Fatalf("got %+v, want %q", res.Content, want)
			}
		})
	}
}

func TestToolProviderAndMountedToolFindNothingOutsideARequest(t *testing.T) {
	t.Parallel()
	_, _, provided := fastmcp.ToolProvider(t.Context(), "m_d_a")
	_, _, mounted := ownerServer().MountedTool(t.Context(), "m_d_a")

	if provided || mounted {
		t.Fatalf("found a provider %v, a mounted server %v", provided, mounted)
	}
}
