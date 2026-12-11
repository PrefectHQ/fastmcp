package fastmcp_test

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// transformedOwnerServer serves tools that transforms rename: the
// server's own transforms, a provider's, and a mounted server's.
func transformedOwnerServer() *fastmcp.Server {
	s := fastmcp.New("parent", quiet())
	addProbe(s)
	s.AddProvider(fixedProvider{name: "plain", tools: []string{"a"}})
	s.AddProvider(fixedProvider{name: "wrapped", tools: []string{"w"}}, fastmcp.WithNamespace("t"),
		fastmcp.WithTransforms(transform.Tools(map[string]transform.ToolConfig{"w": {Name: "wren"}})))
	child := fastmcp.New("child", quiet())
	child.AddProvider(fixedProvider{name: "deep", tools: []string{"x"}})
	child.AddTransform(transform.Tools(map[string]transform.ToolConfig{"x": {Name: "xray"}}))
	s.Mount(child, fastmcp.WithNamespace("m"))
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"a": {Name: "alpha"}}))
	s.AddTransform(transform.PromptsAsTools())
	return s
}

func TestToolProviderFollowsTransforms(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, transformedOwnerServer())
	cases := map[string]string{
		"alpha":      "plain a",
		"a":          "none",
		"t_wren":     "wrapped w",
		"t_w":        "none",
		"m_xray":     "deep x, mounted child xray",
		"m_x":        "none",
		"get_prompt": "none",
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

func TestToolNameBeforeTransformsOutsideARequest(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		server *fastmcp.Server
		name   string
		ok     bool
	}{
		"without transforms": {fastmcp.New("plain", quiet()), "alpha", true},
		"with transforms":    {transformedOwnerServer(), "", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, ok := c.server.ToolNameBeforeTransforms(t.Context(), "alpha"); got != c.name || ok != c.ok {
				t.Errorf("got %q %v, want %q %v", got, ok, c.name, c.ok)
			}
		})
	}
}
