package transform_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// overHTTP connects a client to s over HTTP, where auth checks apply,
// with ts added.
func overHTTP(t *testing.T, s *fastmcp.Server, ts ...fastmcp.Transform) *client.Client {
	t.Helper()
	for _, tr := range ts {
		s.AddTransform(tr)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c, err := client.Connect(t.Context(), client.HTTP(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func allowAll(context.Context, fastmcp.AuthContext) (bool, error) { return true, nil }

func TestASearchWorksBehindAuthMiddleware(t *testing.T) {
	t.Parallel()
	s := searchable()
	s.AddMiddleware(fastmcp.NewAuthMiddleware(fastmcp.AuthCheckFunc(allowAll)))
	c := overHTTP(t, s, transform.RegexSearch(transform.SearchOptions{}))

	got := []string{
		names(call(t, c, "search_tools", map[string]any{"pattern": "get_weather"})),
		call(t, c, "call_tool", map[string]any{"name": "get_weather"}),
		call(t, c, "get_weather", nil),
	}

	if !slices.Equal(got, []string{"get_weather", "sunny", "sunny"}) {
		t.Fatalf("got %q", got)
	}
}

func TestATransformThatAddsARestrictedTagHidesTheTool(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tags")
	fastmcp.AddTool(s, "plain", func(context.Context, struct{}) (string, error) { return "ran", nil },
		fastmcp.Authorize(fastmcp.RestrictTag("admin", "admin")))
	fastmcp.AddTool(s, "other", func(context.Context, struct{}) (string, error) { return "other", nil })
	c := overHTTP(t, s, transform.Tools(map[string]transform.ToolConfig{"plain": {Tags: []string{"admin"}}}))

	listed := toolNames(t, c)
	called := call(t, c, "plain", nil)

	if !slices.Equal(listed, []string{"other"}) || !strings.Contains(called, `unknown tool "plain"`) {
		t.Fatalf("tools %q, call %q", listed, called)
	}
}

func TestAMaskedErrorNamesTheToolAsCalled(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("masked", fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "boom", func(context.Context, struct{}) (string, error) { return "", errors.New("secret") })
	c := serve(t, s, transform.Tools(map[string]transform.ToolConfig{"boom": {Name: "kaboom"}}))

	if got := call(t, c, "kaboom", nil); got != "error: Error calling tool 'kaboom'" {
		t.Fatalf("got %q", got)
	}
}

func TestNullArgumentsAreNoArguments(t *testing.T) {
	t.Parallel()
	s := searchable()
	fastmcp.AddPrompt(s, "greet", func(_ context.Context, a struct {
		Name string `json:"name,omitempty"`
	},
	) (string, error) {
		return "Hello" + a.Name, nil
	})
	c := serve(t, s, transform.PromptsAsTools(), transform.RegexSearch(transform.SearchOptions{AlwaysVisible: []string{"get_prompt"}}))

	got := []string{
		call(t, c, "get_prompt", json.RawMessage(`{"name":"greet","arguments":null}`)),
		call(t, c, "call_tool", json.RawMessage(`{"name":"get_weather","arguments":null}`)),
	}

	if !strings.Contains(got[0], `"content": "Hello"`) || got[1] != "sunny" {
		t.Fatalf("got %q", got)
	}
}

// rawCall returns the result of calling the tool name, as JSON.
func rawCall(t *testing.T, c *client.Client, name string, args any) string {
	t.Helper()
	res, err := c.CallToolRaw(t.Context(), name, args)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"content": res.Content, "structuredContent": res.StructuredContent, "fastmcp": res.Meta["fastmcp"]})
	return string(raw)
}

func TestASearchAnswersAsPythonsDoes(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("weather")
	fastmcp.AddTool(s, "get_weather", func(context.Context, struct {
		City string `json:"city" jsonschema:"City name"`
	},
	) (string, error) {
		return "sunny", nil
	}, fastmcp.Title("Get Weather"), fastmcp.Description("Get the weather for a city."))
	c := serve(t, s, transform.RegexSearch(transform.SearchOptions{}))

	found := rawCall(t, c, "search_tools", map[string]any{"pattern": "weather"})
	none := rawCall(t, c, "search_tools", map[string]any{"pattern": "nothing"})

	tool := `{"name":"get_weather","title":"Get Weather","description":"Get the weather for a city.",` +
		`"inputSchema":{"type":"object","properties":{"city":{"type":"string","description":"City name"}},"required":["city"],"additionalProperties":false},` +
		`"outputSchema":{"type":"object","properties":{"result":{"type":"string"}},"required":["result"],"x-fastmcp-wrap-result":true},"_meta":{"fastmcp":{"tags":[]}}}`
	wantFound := `{"content":[{"type":"text","text":` + quote(`[`+tool+`]`) + `}],"fastmcp":{"wrap_result":true},` +
		`"structuredContent":{"result":[` + sorted(tool) + `]}}`
	wantNone := `{"content":[],"fastmcp":{"wrap_result":true},"structuredContent":{"result":[]}}`
	if found != wantFound || none != wantNone {
		t.Fatalf("found %s\nwant  %s\nnone %s", found, wantFound, none)
	}
}

// sorted returns the JSON object s with its keys sorted, as a client
// decodes it.
func sorted(s string) string {
	var v any
	_ = json.Unmarshal([]byte(s), &v)
	raw, _ := json.Marshal(v)
	return string(raw)
}

func quote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func TestASearchToolHasPythonsOutputSchema(t *testing.T) {
	t.Parallel()
	got := listed(t, searchable(), "search_tools", transform.BM25Search(transform.SearchOptions{}))

	raw, _ := json.Marshal(got["outputSchema"])
	want := `{"properties":{"result":{"anyOf":[{"type":"string"},{"items":{"additionalProperties":true,"type":"object"},"type":"array"}]}},` +
		`"required":["result"],"type":"object","x-fastmcp-wrap-result":true}`
	if string(raw) != want {
		t.Fatalf("got %s", raw)
	}
}

func TestASearchWithASerializerAnswersWithItsText(t *testing.T) {
	t.Parallel()
	c := serve(t, searchable(), transform.RegexSearch(transform.SearchOptions{Serialize: serializeNames}))

	got := rawCall(t, c, "search_tools", map[string]any{"pattern": "^get_"})

	if want := `{"content":[{"type":"text","text":"get_weather"}],"fastmcp":{"wrap_result":true},"structuredContent":{"result":"get_weather"}}`; got != want {
		t.Fatalf("got %s", got)
	}
}

func TestASerializerErrorFailsTheSearch(t *testing.T) {
	t.Parallel()
	failing := func([]*mcp.Tool) (string, error) { return "", errors.New("cannot write") }
	c := serve(t, searchable(), transform.RegexSearch(transform.SearchOptions{Serialize: failing}))

	if got := call(t, c, "search_tools", map[string]any{"pattern": "x"}); got != "error: Error calling tool 'search_tools': cannot write" {
		t.Fatalf("got %q", got)
	}
}

func TestBM25NormalizesText(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("files")
	fastmcp.AddTool(s, "opener", func(context.Context, struct{}) (string, error) { return "", nil },
		fastmcp.Description("Open a ﬁle by path."))
	c := serve(t, s, transform.BM25Search(transform.SearchOptions{Serialize: serializeNames}))

	if got := call(t, c, "search_tools", map[string]any{"query": "FILE"}); got != "opener" {
		t.Fatalf("got %q", got)
	}
}

func TestANegativeMaxResultsPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	transform.RegexSearch(transform.SearchOptions{MaxResults: -1})
}

func TestCatalogToolsPassInputRequestsOn(t *testing.T) {
	t.Parallel()
	ask := func(ctx context.Context) (string, error) {
		answer, err := fastmcp.ElicitValue[string](ctx, "q", "Name?")
		return "hello " + answer.Value, err
	}
	s := fastmcp.New("asks")
	fastmcp.AddResource(s, "app://asks", ask)
	fastmcp.AddPrompt(s, "asks", func(ctx context.Context, _ struct{}) (string, error) { return ask(ctx) })
	fastmcp.AddTool(s, "asks", func(ctx context.Context, _ struct{}) (string, error) { return ask(ctx) })
	answer := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "Ada"}}, nil
	}
	for _, tr := range []fastmcp.Transform{transform.PromptsAsTools(), transform.ResourcesAsTools(), transform.RegexSearch(transform.SearchOptions{})} {
		s.AddTransform(tr)
	}
	c := fastmcptest.Connect(t, s, client.WithElicitationHandler(answer))

	got := []string{
		call(t, c, "read_resource", map[string]any{"uri": "app://asks"}),
		call(t, c, "get_prompt", map[string]any{"name": "asks"}),
		call(t, c, "call_tool", map[string]any{"name": "asks"}),
	}

	if got[0] != "hello Ada" || !strings.Contains(got[1], `"content": "hello Ada"`) || got[2] != "hello Ada" {
		t.Fatalf("got %q", got)
	}
}

// mountedSearch returns a parent server with a tool of its own and a
// child mounted under ch, with the child's secret renamed pub and a
// search over the child's tools.
func mountedSearch() *fastmcp.Server {
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "secret", func(context.Context, struct{}) (string, error) { return "secret ran", nil })
	fastmcp.AddTool(child, "open", func(context.Context, struct{}) (string, error) { return "open ran", nil })
	parent := fastmcp.New("parent")
	fastmcp.AddTool(parent, "parent_only", func(context.Context, struct{}) (string, error) { return "parent ran", nil })
	parent.Mount(child, fastmcp.WithNamespace("ch"), fastmcp.WithTransforms(
		transform.Tools(map[string]transform.ToolConfig{"secret": {Name: "pub"}}),
		transform.RegexSearch(transform.SearchOptions{Serialize: serializeNames}),
	))
	return parent
}

func TestAMountedServersSearchSearchesThatServer(t *testing.T) {
	t.Parallel()
	c := serve(t, mountedSearch())

	got := []string{
		strings.Join(toolNames(t, c), " "),
		call(t, c, "ch_search_tools", map[string]any{"pattern": "."}),
		call(t, c, "ch_call_tool", map[string]any{"name": "pub"}),
		call(t, c, "ch_call_tool", map[string]any{"name": "parent_only"}),
		call(t, c, "ch_call_tool", map[string]any{"name": "secret"}),
	}

	want := []string{
		"ch_call_tool ch_search_tools parent_only", "open pub", "secret ran",
		`error: unknown tool "parent_only"`, `error: unknown tool "secret"`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestASearchAddedToTheChildSearchesTheChild(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "open", func(context.Context, struct{}) (string, error) { return "open ran", nil })
	child.AddTransform(transform.RegexSearch(transform.SearchOptions{Serialize: serializeNames}))
	parent := fastmcp.New("parent")
	fastmcp.AddTool(parent, "parent_only", func(context.Context, struct{}) (string, error) { return "parent ran", nil })
	parent.Mount(child, fastmcp.WithNamespace("ch"))
	c := serve(t, parent)

	got := []string{
		call(t, c, "ch_search_tools", map[string]any{"pattern": "."}),
		call(t, c, "ch_call_tool", map[string]any{"name": "open"}),
		call(t, c, "ch_call_tool", map[string]any{"name": "parent_only"}),
	}

	if want := []string{"open", "open ran", `error: unknown tool "parent_only"`}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestAMountedServersSearchPassesInputRequestsOn(t *testing.T) {
	t.Parallel()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "asks", func(ctx context.Context, _ struct{}) (string, error) {
		answer, err := fastmcp.ElicitValue[string](ctx, "q", "Name?")
		return "hello " + answer.Value, err
	})
	parent := fastmcp.New("parent")
	parent.Mount(child, fastmcp.WithNamespace("ch"), fastmcp.WithTransforms(transform.RegexSearch(transform.SearchOptions{})))
	answer := func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "Ada"}}, nil
	}
	c := fastmcptest.Connect(t, parent, client.WithElicitationHandler(answer))

	if got := call(t, c, "ch_call_tool", map[string]any{"name": "asks"}); got != "hello Ada" {
		t.Fatalf("got %q", got)
	}
}
