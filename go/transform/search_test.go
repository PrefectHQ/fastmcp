package transform_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

func TestSearchesListOnlyTheirToolsAndThePinnedOnes(t *testing.T) {
	t.Parallel()
	c := serve(t, searchable(), transform.RegexSearch(transform.SearchOptions{AlwaysVisible: []string{"get_weather"}}))

	if got := toolNames(t, c); !slices.Equal(got, []string{"call_tool", "get_weather", "search_tools"}) {
		t.Fatalf("got %q", got)
	}
}

func TestRegexSearch(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		opts    transform.SearchOptions
		pattern string
		want    string
	}{
		"by name":             {transform.SearchOptions{}, "^get_", "get_weather"},
		"ignoring case":       {transform.SearchOptions{}, "WEATHER", "get_weather,weather_alerts"},
		"by argument":         {transform.SearchOptions{}, "money", "convert_currency"},
		"at most MaxResults":  {transform.SearchOptions{MaxResults: 1}, "weather", "get_weather"},
		"not the pinned":      {transform.SearchOptions{AlwaysVisible: []string{"get_weather"}}, "weather", "weather_alerts"},
		"not for an app":      {transform.SearchOptions{}, "page", ""},
		"an invalid pattern":  {transform.SearchOptions{}, "(", ""},
		"too long a pattern":  {transform.SearchOptions{}, strings.Repeat("a", 1001), ""},
		"with a serializer":   {transform.SearchOptions{Serialize: serializeNames}, "weather", "get_weather weather_alerts"},
		"named":               {transform.SearchOptions{SearchToolName: "find"}, "weather", "get_weather,weather_alerts"},
		"the search tool own": {transform.SearchOptions{SearchToolName: "find"}, "^search_tools$", "search_tools"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cl := serve(t, searchable(), transform.RegexSearch(c.opts))

			got := names(call(t, cl, or(c.opts.SearchToolName, "search_tools"), map[string]any{"pattern": c.pattern}))

			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func serializeNames(tools []*mcp.Tool) (string, error) {
	out := make([]string, len(tools))
	for i, t := range tools {
		out[i] = t.Name
	}
	return strings.Join(out, " "), nil
}

func or(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
}

func TestBM25Search(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		query string
		want  string
	}{
		"ranked":            {"weather alerts", "weather_alerts,get_weather"},
		"by description":    {"currencies", "convert_currency"},
		"nothing in common": {"zebra", ""},
		"no terms":          {"a ! b", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cl := serve(t, searchable(), transform.BM25Search(transform.SearchOptions{}))

			if got := names(call(t, cl, "search_tools", map[string]any{"query": c.query})); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestBM25SearchOfNoTools(t *testing.T) {
	t.Parallel()
	c := serve(t, fastmcp.New("empty"), transform.BM25Search(transform.SearchOptions{}))

	if got := call(t, c, "search_tools", map[string]any{"query": "weather"}); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestSearchCallTool(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		args map[string]any
		want string
	}{
		"a found tool":       {map[string]any{"name": "get_weather"}, "sunny"},
		"with arguments":     {map[string]any{"name": "convert_currency", "arguments": map[string]any{"amount": 1}}, "converted"},
		"with bad arguments": {map[string]any{"name": "convert_currency", "arguments": map[string]any{"amount": "x"}}, "error: invalid arguments"},
		"an unknown tool":    {map[string]any{"name": "missing"}, `error: unknown tool "missing"`},
		"an app's tool":      {map[string]any{"name": "page"}, `error: unknown tool "page"`},
		"itself":             {map[string]any{"name": "call_tool"}, `error: "call_tool" is a search tool`},
		"the search tool":    {map[string]any{"name": "search_tools"}, `error: "search_tools" is a search tool`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cl := serve(t, searchable(), transform.RegexSearch(transform.SearchOptions{}))

			if got := call(t, cl, "call_tool", c.args); !strings.HasPrefix(got, c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestASearchHidesToolsFromTheListButNotFromCalls(t *testing.T) {
	t.Parallel()
	c := serve(t, searchable(), transform.BM25Search(transform.SearchOptions{CallToolName: "run"}))

	got := []string{call(t, c, "get_weather", nil), call(t, c, "run", map[string]any{"name": "get_weather"})}

	if !slices.Equal(got, []string{"sunny", "sunny"}) {
		t.Fatalf("got %q", got)
	}
}

// described serves a tool whose schema has an argument that is not an
// object, and one whose description is empty.
type described struct{ fastmcp.BaseProvider }

func (described) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "odd", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"flag": true, "plain": map[string]any{"type": "string"}, "noted": map[string]any{"description": "a special note"},
	}}}}, nil
}

func TestSearchesMatchArgumentDescriptionsOnly(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("odd")
	s.AddProvider(described{})
	c := serve(t, s, transform.RegexSearch(transform.SearchOptions{}))

	got := []string{
		names(call(t, c, "search_tools", map[string]any{"pattern": "special"})),
		names(call(t, c, "search_tools", map[string]any{"pattern": "string"})),
	}

	if !slices.Equal(got, []string{"odd", ""}) {
		t.Fatalf("got %q", got)
	}
}
