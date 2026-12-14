package fastmcp_test

import (
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestComponentTagsReadsBothForms(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		meta mcp.Meta
		want []string
	}{
		{"nil", nil, nil},
		{"no namespace", mcp.Meta{"x": 1}, nil},
		{"namespace is not a map", mcp.Meta{"fastmcp": "x"}, nil},
		{"no tags", mcp.Meta{"fastmcp": map[string]any{}}, nil},
		{"tags are not a list", mcp.Meta{"fastmcp": map[string]any{"tags": "a"}}, nil},
		{"in process", mcp.Meta{"fastmcp": map[string]any{"tags": []string{"a", "b"}}}, []string{"a", "b"}},
		{"SDK namespace", mcp.Meta{"fastmcp": mcp.Meta{"tags": []string{"admin"}}}, []string{"admin"}},
		{"decoded", mcp.Meta{"fastmcp": map[string]any{"tags": []any{"a", 3, "b"}}}, []string{"a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := fastmcp.ComponentTags(tt.meta); !slices.Equal(got, tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestComponentTagsDoesNotExposeTheStoredSlice(t *testing.T) {
	t.Parallel()
	meta := mcp.Meta{"fastmcp": map[string]any{"tags": []string{"a"}}}

	fastmcp.ComponentTags(meta)[0] = "changed"

	if !fastmcp.HasTag(meta, "a") {
		t.Fatal("the caller changed the stored tags")
	}
}

func TestHasTagOnAListedTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tags")
	fastmcp.AddTool(s, "t", says[noParams]("x"), fastmcp.Tags("beta", "alpha"))
	meta := listedTool(t, connect(t, s), "t").Meta

	got := []bool{fastmcp.HasTag(meta, "alpha"), fastmcp.HasTag(meta, "gamma")}

	if !slices.Equal(got, []bool{true, false}) {
		t.Fatalf("got %v", got)
	}
}

func TestComponentTagsReturnsNilForAnEmptyList(t *testing.T) {
	t.Parallel()
	meta := mcp.Meta{"fastmcp": map[string]any{"tags": []string{}}}
	if got := fastmcp.ComponentTags(meta); got != nil {
		t.Fatalf("got %#v, want nil", got)
	}
}

func TestMetadataTagsStillRestrictToolAccess(t *testing.T) {
	t.Parallel()
	auth := fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(fastmcp.RestrictTag("admin", "admin")))
	s := fastmcp.New("tags", auth)
	empty := fastmcp.New("tags", auth)
	fastmcp.AddTool(s, "secret", hello, fastmcp.Meta(mcp.Meta{"fastmcp": mcp.Meta{"tags": []string{"admin"}}}))
	cs := connect(t, s)
	call := probes["call"]
	if got, want := call(t.Context(), cs), call(t.Context(), connect(t, empty)); got != want {
		t.Errorf("restricted tool returned %q, unknown returned %q", got, want)
	}
	if got := listed(t, cs); len(got) != 0 {
		t.Errorf("listed %v", got)
	}
}
