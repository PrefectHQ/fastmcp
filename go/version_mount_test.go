package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/middleware"
)

// newestTools only advertises the current schema.
type newestTools struct{ fastmcp.BaseMiddleware }

func (newestTools) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	res.Tools = slices.DeleteFunc(res.Tools, func(tool *mcp.Tool) bool { return fastmcp.ComponentVersion(tool.Meta) == "1.0" })
	return res, nil
}

func TestParentAliasRespectsChildMiddleware(t *testing.T) {
	t.Parallel()
	child := versionedServer(false)
	child.AddMiddleware(newestTools{})
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	addVersionAliases(parent)
	list, err := connect(t, parent).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(list.Tools); !slices.Equal(got, []string{"t_t"}) {
		t.Fatalf("got %q", got)
	}
}

func TestParentAliasRespectsChildVisibility(t *testing.T) {
	t.Parallel()
	child := versionedServer(false)
	child.Disable(fastmcp.Match{Version: &fastmcp.VersionSpec{EQ: "1.0"}})
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	addVersionAliases(parent)
	cs := connect(t, parent)
	if got := reached(t, cs, nil); !slices.Equal(got, []string{"unknown", "unknown", "unknown", "unknown"}) {
		t.Fatalf("got %q", got)
	}
}

func TestParentAliasOnlyRelistsWhenAVersionChanges(t *testing.T) {
	t.Parallel()
	var lists atomic.Int32
	child := versionedServer(false)
	child.AddMiddleware(countingListMiddleware{lists: &lists})
	fastmcp.AddTool(child, "other", hello)
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	addVersionAliases(parent)
	cs := connect(t, parent)
	lists.Store(0)
	if _, err := cs.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got := lists.Load(); got != 2 {
		t.Errorf("got %d child lists, want the normal list and one fallback", got)
	}
}

type refuseFallback struct{ fastmcp.BaseMiddleware }

func (refuseFallback) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err == nil && len(res.Tools) == 1 && fastmcp.ComponentVersion(res.Tools[0].Meta) == "1.0" {
		return nil, errors.New("cannot list fallback")
	}
	return res, err
}

func TestParentAliasCannotListAFailedChildProjection(t *testing.T) {
	t.Parallel()
	child := versionedServer(false)
	child.AddMiddleware(refuseFallback{})
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	addVersionAliases(parent)
	list, err := connect(t, parent).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(list.Tools); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestParentAliasDoesNotPinANestedChildCall(t *testing.T) {
	t.Parallel()
	child := versionedServer(false)
	fastmcp.AddTool(child, "inner", func(context.Context, struct{}) (string, error) { return "inner version two", nil }, fastmcp.Versioned("2.0"))
	fastmcp.AddTool(child, "outer", func(ctx context.Context, _ struct{}) (string, error) {
		res, err := fastmcp.CallTool(ctx, "inner", map[string]any{})
		if err != nil {
			return "", err
		}
		block, _ := res.Content[0].(*mcp.TextContent)
		return block.Text, nil
	}, fastmcp.Versioned("1.0"))
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	addVersionAliases(parent)
	cs := connect(t, parent)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "t_outer", Meta: versionMeta("1.0"), Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := textOf(t, res); got != "inner version two" {
		t.Fatalf("got %q", got)
	}
}

func TestParentAliasesUseACachedChildCatalog(t *testing.T) {
	t.Parallel()
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	child := versionedServer(false)
	child.AddMiddleware(cache)
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	addVersionAliases(parent)
	cs := connect(t, parent)
	checkVersionLists(t, cs)
	checkVersionLists(t, cs)
	if got := cache.Statistics().ListTools.Hits; got == 0 {
		t.Fatal("expected the second tool list to hit the child cache")
	}
}

func TestParentAliasWithNoVisibilityRuleListsOnlyItsVersions(t *testing.T) {
	t.Parallel()
	child := versionedServer(false)
	parent := fastmcp.New("parent", quiet())
	parent.Mount(child)
	parent.AddTransform(newestAlias{})
	list, err := connect(t, parent).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(list.Tools); !slices.Equal(got, []string{"t", "t_t"}) {
		t.Fatalf("tools = %q", got)
	}
	if got := fmt.Sprint(list.Tools[1].Meta["fastmcp"]); got != "map[tags:[beta] version:2.0 versions:[2.0]]" {
		t.Errorf("got %s", got)
	}
}

func TestAliasesAcrossNestedAndTransformedMounts(t *testing.T) {
	t.Parallel()
	for name, mount := range map[string]func(*fastmcp.Server, *fastmcp.Server){
		"grandchild": func(parent, child *fastmcp.Server) {
			middle := fastmcp.New("middle", quiet())
			middle.Mount(child)
			parent.Mount(middle)
			parent.AddTransform(aliasVersions{})
		},
		"child transform": func(parent, child *fastmcp.Server) {
			child.AddTransform(fastmcp.BaseTransform{})
			parent.Mount(child)
			parent.AddTransform(aliasVersions{})
		},
		"mount transform": func(parent, child *fastmcp.Server) {
			parent.Mount(child, fastmcp.WithTransforms(fastmcp.BaseTransform{}))
			parent.AddTransform(aliasVersions{})
		},
		"child aliases": func(parent, child *fastmcp.Server) {
			child.AddTransform(aliasVersions{})
			parent.Mount(child)
		},
		"mount aliases": func(parent, child *fastmcp.Server) {
			parent.Mount(child, fastmcp.WithTransforms(aliasVersions{}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := fastmcp.New("parent", quiet())
			mount(parent, versionedServer(false))
			parent.Disable(fastmcp.Match{Keys: []string{"tool:t@2.0", "prompt:p@2.0", "resource:data://r@2.0", "template:data://t/{id}@2.0"}})
			cs := connect(t, parent)
			checkVersionLists(t, cs)
			if got := reached(t, cs, "2.0"); !slices.Equal(got, []string{"unknown", "unknown", "unknown", "unknown"}) {
				t.Errorf("versions = %q, want all hidden", got)
			}
			if got := reached(t, cs, nil); !slices.Equal(got, []string{"1.0", "1.0", "1.0", "1.0"}) {
				t.Errorf("versions = %q, want 1.0 for each", got)
			}
		})
	}
}

func TestParentAliasesOfNamespacedComponents(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("parent", quiet())
	s.Mount(versionedServer(false), fastmcp.WithToolNames(map[string]string{"t": "calc"}), fastmcp.WithNamespace("api"))
	s.AddTransform(aliasVersions{})
	s.Disable(fastmcp.Match{Keys: []string{
		"tool:api_calc@2.0", "prompt:api_p@2.0", "resource:data://api/r@2.0", "template:data://api/t/{id}@2.0",
	}})
	cs := connect(t, s)
	checkVersionLists(t, cs)
	if got := textOf(t, callTool(t, cs, "api_calc", map[string]any{})); got != "1.0" {
		t.Errorf("got %s, want 1.0", got)
	}
}

func TestAllAliasesFallBackWhenTheParentDisablesTheNewestVersion(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("parent", quiet())
	s.Mount(versionedServer(false), fastmcp.WithNamespace("api"))
	s.AddTransform(aliasVersions{})
	s.Disable(fastmcp.Match{Version: &fastmcp.VersionSpec{EQ: "2.0"}})
	cs := connect(t, s)
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := toolNames(list.Tools); !slices.Equal(got, []string{"api_t", "t_api_t"}) {
		t.Fatalf("got %q", got)
	}
	if a, b := fastmcp.ComponentVersion(list.Tools[0].Meta), fastmcp.ComponentVersion(list.Tools[1].Meta); a != "1.0" || b != "1.0" {
		t.Errorf("versions = %q, %q, want 1.0 for both", a, b)
	}
}
