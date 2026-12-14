package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// aliasVersions keeps the original addresses alongside the renamed ones.
type aliasVersions struct{ renaming }

func (a aliasVersions) ListTools(ctx context.Context, items []*mcp.Tool) ([]*mcp.Tool, error) {
	aliases, err := a.renaming.ListTools(ctx, items)
	return slices.Concat(items, aliases), err
}

func (a aliasVersions) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if strings.HasPrefix(name, "t_") {
		return a.renaming.GetTool(ctx, name, next)
	}
	return next(ctx, name)
}

func (a aliasVersions) ListPrompts(ctx context.Context, items []*mcp.Prompt) ([]*mcp.Prompt, error) {
	aliases, err := a.renaming.ListPrompts(ctx, items)
	return slices.Concat(items, aliases), err
}

func (a aliasVersions) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	if strings.HasPrefix(req.Params.Name, "p_") {
		return a.renaming.GetPrompt(ctx, req, next)
	}
	return next(ctx, req)
}

func (a aliasVersions) ListResources(ctx context.Context, items []*mcp.Resource) ([]*mcp.Resource, error) {
	aliases, err := a.renaming.ListResources(ctx, items)
	return slices.Concat(items, aliases), err
}

func (a aliasVersions) ListResourceTemplates(ctx context.Context, items []*mcp.ResourceTemplate) ([]*mcp.ResourceTemplate, error) {
	aliases, err := a.renaming.ListResourceTemplates(ctx, items)
	return slices.Concat(items, aliases), err
}

func (a aliasVersions) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.ReadResourceFunc) (*mcp.ReadResourceResult, bool, error) {
	if strings.HasPrefix(req.Params.URI, "view://") {
		return a.renaming.ReadResource(ctx, req, next)
	}
	return next(ctx, req)
}

func addVersionAliases(s *fastmcp.Server) {
	s.AddTransform(aliasVersions{})
	s.Disable(fastmcp.Match{Keys: []string{"tool:t@2.0", "prompt:p@2.0", "resource:data://r@2.0", "template:data://t/{id}@2.0"}})
}

func aliasServer() *fastmcp.Server {
	s := versionedServer(false)
	addVersionAliases(s)
	return s
}

func mountedAliases() *fastmcp.Server {
	s := fastmcp.New("parent", quiet(), withTestStateKey())
	s.Mount(aliasServer())
	return s
}

func parentAliases() *fastmcp.Server {
	s := fastmcp.New("parent", quiet(), withTestStateKey())
	s.Mount(versionedServer(false))
	addVersionAliases(s)
	return s
}

func TestAliasVersionFallback(t *testing.T) {
	t.Parallel()
	for placement, build := range map[string]func() *fastmcp.Server{"local": aliasServer, "child": mountedAliases, "parent": parentAliases} {
		t.Run(placement, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, build())
			for name, c := range map[string]struct {
				version any
				want    string
			}{
				"default":             {nil, "1.0"},
				"visible pin":         {"1.0", "1.0"},
				"hidden pin":          {"2.0", "unknown"},
				"hidden range winner": {map[string]any{"gte": "1.0"}, "unknown"},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					if got := reached(t, cs, c.version); !slices.Equal(got, []string{c.want, c.want, c.want, c.want}) {
						t.Errorf("versions = %q, want %q for each", got, c.want)
					}
				})
			}
		})
	}
}

func TestAliasVersionLists(t *testing.T) {
	t.Parallel()
	for placement, build := range map[string]func() *fastmcp.Server{"local": aliasServer, "child": mountedAliases, "parent": parentAliases} {
		t.Run(placement, func(t *testing.T) {
			t.Parallel()
			checkVersionLists(t, connect(t, build()))
		})
	}
}

func checkVersionLists(t *testing.T, cs *mcp.ClientSession) {
	t.Helper()
	ctx := t.Context()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompts, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertAliasVersions(t, tools.Tools, func(x *mcp.Tool) mcp.Meta { return x.Meta })
	assertAliasVersions(t, prompts.Prompts, func(x *mcp.Prompt) mcp.Meta { return x.Meta })
	assertAliasVersions(t, resources.Resources, func(x *mcp.Resource) mcp.Meta { return x.Meta })
	assertAliasVersions(t, templates.ResourceTemplates, func(x *mcp.ResourceTemplate) mcp.Meta { return x.Meta })
}

func assertAliasVersions[T any](t *testing.T, items []T, meta func(T) mcp.Meta) {
	t.Helper()
	var got []string
	for _, item := range items {
		got = append(got, fmt.Sprint(meta(item)["fastmcp"]))
	}
	want := []string{"map[tags:[] version:1.0 versions:[1.0]]", "map[tags:[beta] version:2.0 versions:[2.0 1.0]]"}
	if !slices.Equal(got, want) {
		t.Errorf("%T: got %q, want %q", items, got, want)
	}
}

func TestAliasVersionCompletion(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ref  *mcp.CompleteReference
		arg  string
		want string
	}{
		"prompt":         {promptRef("p"), "topic", "1.0"},
		"prompt alias":   {promptRef("p_p"), "topic", "2.0"},
		"template":       {&mcp.CompleteReference{Type: "ref/resource", URI: "data://t/{id}"}, "id", "1.0"},
		"template alias": {&mcp.CompleteReference{Type: "ref/resource", URI: "view://t/{id}"}, "id", "2.0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("completions", quiet())
			for _, v := range []string{"1.0", "2.0"} {
				fn := func(context.Context, string, map[string]string) ([]string, error) { return []string{v}, nil }
				fastmcp.AddPrompt(s, "p", func(context.Context, topicArgs) (string, error) { return v, nil }, fastmcp.Versioned(v), fastmcp.Complete("topic", fn))
				fastmcp.AddResourceTemplate(s, "data://t/{id}", func(context.Context, idParams) (string, error) { return v, nil }, fastmcp.Versioned(v), fastmcp.Complete("id", fn))
			}
			addVersionAliases(s)
			res, err := complete(t, s, c.ref, c.arg, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Completion.Values; !slices.Equal(got, []string{c.want}) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestParentAliasesRefuseHiddenVersionPins(t *testing.T) {
	t.Parallel()
	got := reached(t, connect(t, parentAliases()), "2.0")
	if !slices.Equal(got, []string{"unknown", "unknown", "unknown", "unknown"}) {
		t.Errorf("versions = %q, want all hidden", got)
	}
}

func TestAliasVersionSchema(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("schemas", quiet())
	fastmcp.AddTool(s, "t", func(context.Context, struct{}) (string, error) { return "one", nil }, fastmcp.Versioned("1.0"))
	fastmcp.AddTool(s, "t", func(_ context.Context, in topicArgs) (string, error) { return in.Topic, nil }, fastmcp.Versioned("2.0"))
	addVersionAliases(s)
	cs := connect(t, s)
	if got := textOf(t, callTool(t, cs, "t", map[string]any{})); got != "one" {
		t.Errorf("t = %q, want one", got)
	}
	if got := textOf(t, callTool(t, cs, "t_t", map[string]any{"topic": "two"})); got != "two" {
		t.Errorf("t_t = %q, want two", got)
	}
}

// catalogAlias appends a synthetic entry that only appears in the full catalog.
type catalogAlias struct {
	aliasVersions
	fail string
}

func (a catalogAlias) ListTools(ctx context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	aliases, err := a.aliasVersions.ListTools(ctx, tools)
	if len(tools) < 2 {
		return aliases, err
	}
	if fastmcp.ComponentVersion(tools[0].Meta) == a.fail {
		return nil, errors.New("cannot list version")
	}
	return append(aliases, &mcp.Tool{Name: "index", InputSchema: map[string]any{"type": "object"}}), nil
}

func catalogServer(fail string) *fastmcp.Server {
	s := versionedServer(false)
	fastmcp.AddTool(s, "z", hello)
	s.AddTransform(catalogAlias{fail: fail})
	s.Disable(fastmcp.Match{Keys: []string{"tool:t@2.0", "tool:t_t@1.0"}})
	return s
}

func TestAliasVersionKeepsTheFullCatalogAndFiltersOlderVersions(t *testing.T) {
	t.Parallel()
	res, err := connect(t, catalogServer("")).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(res.Tools); !slices.Equal(got, []string{"index", "t", "t_t", "t_z", "z"}) {
		t.Fatalf("tools = %q", got)
	}
	if got := fmt.Sprint(res.Tools[2].Meta["fastmcp"]); got != "map[tags:[beta] version:2.0 versions:[2.0]]" {
		t.Errorf("visible versions = %s", got)
	}
}

func TestAliasVersionReportsACatalogFailure(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"1.0", "2.0"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			_, err := connect(t, catalogServer(version)).ListTools(t.Context(), nil)
			if err == nil || !strings.Contains(err.Error(), "cannot list version") {
				t.Errorf("got %v, want list failure", err)
			}
		})
	}
}

type newestAlias struct{ aliasVersions }

func (a newestAlias) ListTools(ctx context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	if len(tools) == 1 && fastmcp.ComponentVersion(tools[0].Meta) == "1.0" {
		return tools, nil
	}
	return a.aliasVersions.ListTools(ctx, tools)
}

func TestAliasVersionOnlyPresentOnTheNewest(t *testing.T) {
	t.Parallel()
	s := versionedServer(false)
	s.AddTransform(newestAlias{})
	s.Disable(fastmcp.Match{Keys: []string{"tool:t@2.0"}})
	cs := connect(t, s)
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(list.Tools); !slices.Equal(got, []string{"t", "t_t"}) {
		t.Errorf("tools: %q", got)
	}
	_, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "t_t", Meta: versionMeta("1.0")})
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("t_t@1.0 = %v, want unknown", err)
	}
}

func TestAliasVersionNotifications(t *testing.T) {
	t.Parallel()
	s := aliasServer()
	sent := sentUpdates(s)
	subscribeAs(t, s, "read", "data://r", "data://t/1")
	if err := s.NotifyResourceUpdated(t.Context(), "data://r"); err != nil {
		t.Fatal(err)
	}
	if err := s.NotifyResourceUpdated(t.Context(), "data://t/1"); err != nil {
		t.Fatal(err)
	}
	if got := sent(); !slices.Equal(got, []string{"data://r", "data://t/1"}) {
		t.Errorf("notifications = %q", got)
	}
}

type collidingAliases struct{ fastmcp.BaseTransform }

func (collidingAliases) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	slices.Reverse(tools)
	var out []*mcp.Tool
	for _, t := range tools {
		alias := *t
		alias.Name = "shared"
		out = append(out, t, &alias)
	}
	return out, nil
}

func TestAliasVersionFirstVisibleCollisionWins(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ hidden, want string }{
		"both available": {"none", "z"},
		"first hidden":   {"z", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("collisions", quiet())
			for _, source := range []string{"a", "z"} {
				for _, v := range []string{"1.0", "2.0"} {
					fastmcp.AddTool(s, source, hello, fastmcp.Versioned(v), fastmcp.Description(source), fastmcp.Tags(source))
				}
			}
			s.AddTransform(collidingAliases{})
			s.Disable(fastmcp.Match{Keys: []string{"tool:shared@2.0"}})
			s.Disable(fastmcp.Match{Names: []string{"shared"}, Tags: []string{c.hidden}})
			list, err := connect(t, s).ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if names := toolNames(list.Tools); !slices.Equal(names, []string{"a", "shared", "z"}) {
				t.Fatalf("got %q", names)
			}
			if got := list.Tools[1].Description; got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}
