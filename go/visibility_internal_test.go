package fastmcp

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAReadNoComponentAnswersIsNotDisabled(t *testing.T) {
	t.Parallel()
	s := New("s")
	s.Disable(Match{Names: []string{"data://other"}})

	if s.readDisabled(t.Context(), "data://nowhere", s.currentProviders()) {
		t.Fatal("disabled")
	}
}

func TestAnOwnComponentTheSDKNoLongerListsCountsAsDisabled(t *testing.T) {
	t.Parallel()
	s := New("s")
	s.Disable(Match{Names: []string{"data://other"}})
	// A removal under way: the route and the registration are still
	// there, the SDK's entries are gone.
	routes := []*templateRoute{{authored: "gone://{id}"}}

	fixedOff, routeOff := s.ownReadDisabled(t.Context(), "data://gone", true, routes)

	if !fixedOff.disabled || !routeOff[0].disabled {
		t.Fatalf("%v %v", fixedOff, routeOff)
	}
}

func TestAScreenedCallOfAToolNoLongerServedIsNotChecked(t *testing.T) {
	t.Parallel()
	s := New("s")
	ctx := context.WithValue(t.Context(), screenedKey{}, &screenedCall{server: s, name: "gone"})
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "gone"}}

	if err := s.checkOwnHeaders(ctx, req); err != nil {
		t.Fatal(err)
	}
}

func TestReadDisabledFollowsTheRead(t *testing.T) {
	t.Parallel()
	s := New("s")
	AddResourceTemplate(s, "own://{id}", func(context.Context, struct {
		ID string `json:"id"`
	},
	) (string, error) {
		return "", nil
	})
	s.MCP().AddResource(&mcp.Resource{URI: "data://direct", Name: "direct", Meta: mcp.Meta{"fastmcp": map[string]any{"tags": []any{"internal"}}}},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) { return nil, nil })
	s.Disable(Match{Tags: []string{"internal"}})

	if s.readDisabled(t.Context(), "own://1", s.currentProviders()) || !s.readDisabled(t.Context(), "data://direct", s.currentProviders()) {
		t.Fatal("wrong")
	}
}

func TestStrippingHeaderBindingsKeepsABooleanProperty(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"extra":  true,
		"region": map[string]any{"type": "string", "x-mcp-header": "Region"},
	}}

	got := withoutHeaderBindings(schema)

	props, _ := got["properties"].(map[string]any)
	region, _ := props["region"].(map[string]any)
	if props["extra"] != true || len(region) != 1 {
		t.Fatalf("%v", got)
	}
}

func TestAHeaderKeywordThatIsNotAStringBindsNothing(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"region": map[string]any{"type": "string", "x-mcp-header": 5},
	}}

	if got := headerBindings(schema); got != nil {
		t.Fatalf("%v", got)
	}
}

func TestACallOutsideDispatchIsCheckedAsItIs(t *testing.T) {
	t.Parallel()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "deploy"}}

	if got := sentRequest(t.Context(), req); got != req {
		t.Fatalf("%v", got)
	}
}

func TestCatalogListsPreserveTheToolOwner(t *testing.T) {
	t.Parallel()
	source := &listedResources{Provider: &versionedComponents{}}
	var path toolPath
	if !follow(t.Context(), source, "read", &path) || path.provider != nil {
		t.Fatal("the catalog wrapper hid a server-owned tool")
	}
}

func TestCatalogsRecognizeMountedTemplateTwins(t *testing.T) {
	t.Parallel()
	parent := New("parent")
	child := New("child")
	serve := func(context.Context, struct {
		ID string `json:"id"`
	},
	) (string, error) {
		return "ok", nil
	}
	AddResourceTemplate(parent, "skill://{id}", serve, Tags("internal"))
	AddResourceTemplate(child, "skill://{id}", serve)
	parent.Mount(child)
	parent.Disable(Match{Tags: []string{"internal"}})

	if parent.readDisabled(t.Context(), "skill://example", parent.catalogProviders(t.Context())) {
		t.Fatal("the catalog did not recognize the mounted template")
	}
}
