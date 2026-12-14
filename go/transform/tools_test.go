package transform_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

type findArgs struct {
	Query string `json:"query" jsonschema:"What to find"`
	Limit int    `json:"limit,omitempty" default:"10"`
	Debug bool   `json:"debug,omitempty"`
}

// finder returns a server with the tool find, which answers with its
// arguments, and the tool other.
func finder() *fastmcp.Server {
	s := fastmcp.New("finder")
	fastmcp.AddTool(s, "find", func(_ context.Context, in findArgs) (string, error) {
		return fmt.Sprintf("%s/%d/%v", in.Query, in.Limit, in.Debug), nil
	}, fastmcp.Description("Find things."), fastmcp.Tags("search"), fastmcp.Meta(map[string]any{"owner": "me"}))
	fastmcp.AddTool(s, "other", func(context.Context, struct{}) (string, error) { return "other", nil })
	return s
}

func TestTheListedToolMatchesTheCalledToolWhenARenameShadowsAnEarlierName(t *testing.T) {
	t.Parallel()
	c := serve(t, finder(), transform.Tools(map[string]transform.ToolConfig{
		"other": {Name: "find", Description: "replacement"},
	}))

	tools, err := c.ListTools(t.Context())
	if err != nil || len(tools) != 1 || tools[0].Description != "replacement" {
		t.Fatalf("got %v, %v", tools, err)
	}
	if got := call(t, c, "find", nil); got != "other" {
		t.Fatalf("got %q, want other", got)
	}
}

func TestAnUnavailableRenameSourceLeavesTheListedToolCallable(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"missing", "hidden"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			s := finder()
			fastmcp.AddTool(s, "hidden", func(context.Context, struct{}) (string, error) {
				return "private", nil
			}, fastmcp.Authorize(fastmcp.RequireScopes("admin")))
			c := serve(t, s, transform.Tools(map[string]transform.ToolConfig{source: {Name: "other"}}))

			if names := toolNames(t, c); !slices.Equal(names, []string{"find", "other"}) {
				t.Fatalf("listed %v", names)
			}
			if got := call(t, c, "other", nil); got != "other" {
				t.Fatalf("got %q, want other", got)
			}
		})
	}
}

func TestToolsChangeACall(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		config transform.ToolConfig
		tool   string
		args   map[string]any
		want   string
	}{
		"renamed":      {transform.ToolConfig{Name: "lookup"}, "lookup", map[string]any{"query": "a"}, "a/10/false"},
		"another tool": {transform.ToolConfig{Name: "lookup"}, "other", nil, "other"},
		"old name": {
			transform.ToolConfig{Name: "lookup"},
			"find",
			map[string]any{"query": "a"},
			`protocol: calling "tools/call": unknown tool "find"`,
		},
		"renamed argument": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"query": {Name: "q"}}}, "find", map[string]any{"q": "a"}, "a/10/false",
		},
		"old argument name": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"query": {Name: "q"}}},
			"find",
			map[string]any{"query": "a"},
			`error: invalid arguments: "query" is not in the schema`,
		},
		"new default": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"limit": {Default: 3}}}, "find", map[string]any{"query": "a"}, "a/3/false",
		},
		"hidden with a value": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"debug": {Hide: true, Default: true}}},
			"find",
			map[string]any{"query": "a"},
			"a/10/true",
		},
		"hidden with a function": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"limit": {Hide: true, DefaultFunc: func() any { return 7 }}}},
			"find",
			map[string]any{"query": "a"},
			"a/7/false",
		},
		"hidden argument given": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"debug": {Hide: true}}},
			"find",
			map[string]any{"query": "a", "debug": true},
			"error: invalid arguments",
		},
		"required": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"limit": {Required: true}}},
			"find",
			map[string]any{"query": "a"},
			`error: invalid arguments: "limit" is required`,
		},
		"retyped": {
			transform.ToolConfig{Arguments: map[string]transform.Arg{"query": {Type: &jsonschema.Schema{Type: "string", Enum: []any{"x"}}}}},
			"find",
			map[string]any{"query": "y"},
			"error: invalid arguments",
		},
		"wrapped": {
			transform.ToolConfig{Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				query, _ := args["query"].(string)
				args["query"] = strings.ToUpper(query)
				res, err := forward.Call(ctx, args)
				if err != nil {
					return nil, err
				}
				text, _ := res.Content[0].(*mcp.TextContent)
				return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("wrapped " + text.Text)}}, nil
			}}, "find", map[string]any{"query": "a"}, "wrapped A/10/false",
		},
		"raw": {
			transform.ToolConfig{
				Arguments: map[string]transform.Arg{"query": {Name: "q"}},
				Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
					return forward.CallRaw(ctx, map[string]any{"query": args["q"], "limit": 1})
				},
			}, "find", map[string]any{"q": "a"}, "a/1/false",
		},
		"unexpected argument": {
			transform.ToolConfig{Fn: func(ctx context.Context, _ map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				return forward.Call(ctx, map[string]any{"query": "a", "z": 1, "y": 2})
			}}, "find", map[string]any{"query": "a"}, "error: unexpected arguments: y, z",
		},
		"missing argument": {
			transform.ToolConfig{Fn: func(ctx context.Context, _ map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				return forward.Call(ctx, map[string]any{})
			}}, "find", map[string]any{"query": "a"}, "error: missing required arguments: query",
		},
		"arguments that do not marshal": {
			transform.ToolConfig{Fn: func(ctx context.Context, _ map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				return forward.CallRaw(ctx, map[string]any{"query": func() {}})
			}}, "find", map[string]any{"query": "a"}, `error: Error calling tool 'find': transform: tool "find": arguments: json: unsupported type: func()`,
		},
		"failing function": {
			transform.ToolConfig{Fn: func(context.Context, map[string]any, transform.Forward) (*fastmcp.ToolResult, error) {
				return nil, errors.New("no")
			}}, "find", map[string]any{"query": "a"}, "error: Error calling tool 'find': no",
		},
		"empty result": {
			transform.ToolConfig{Fn: func(context.Context, map[string]any, transform.Forward) (*fastmcp.ToolResult, error) {
				return nil, nil
			}}, "find", map[string]any{"query": "a"}, "",
		},
		"tool error through forward": {
			transform.ToolConfig{Fn: func(ctx context.Context, _ map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				return forward.CallRaw(ctx, map[string]any{"query": 1})
			}}, "find", map[string]any{"query": "a"}, "error: invalid arguments",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cl := serve(t, finder(), transform.Tools(map[string]transform.ToolConfig{"find": c.config}))

			if got := call(t, cl, c.tool, c.args); !strings.HasPrefix(got, c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// listed returns the tool the server lists under name, as JSON.
func listed(t *testing.T, s *fastmcp.Server, name string, ts ...fastmcp.Transform) map[string]any {
	t.Helper()
	tools, err := serve(t, s, ts...).ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == name })
	if i < 0 {
		t.Fatalf("no tool %q", name)
	}
	raw, _ := json.Marshal(tools[i])
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func TestToolsChangeADefinition(t *testing.T) {
	t.Parallel()
	tr := transform.Tools(map[string]transform.ToolConfig{"find": {
		Name: "lookup", Title: "Look up", Description: "Look things up.", Tags: []string{"b", "a", "b"},
		Meta:         map[string]any{"fastmcp": map[string]any{"extra": true}, "team": "x"},
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true},
		OutputSchema: &jsonschema.Schema{Type: "object"},
		Arguments: map[string]transform.Arg{
			"query": {
				Name: "q", Description: "The query.", Examples: []any{"cats"},
				Type: &jsonschema.Schema{Type: "string", MinLength: jsonschema.Ptr(1), Extra: map[string]any{"x-ui": "box"}},
			},
			"limit": {Default: 3},
		},
	}})

	got := listed(t, finder(), "lookup", tr)

	raw, _ := json.Marshal(map[string]any{
		"title": got["title"], "description": got["description"], "annotations": got["annotations"],
		"_meta": got["_meta"], "inputSchema": got["inputSchema"], "outputSchema": got["outputSchema"],
	})
	want := `{"_meta":{"fastmcp":{"extra":true,"tags":["a","b"]},"team":"x"},"annotations":{"idempotentHint":false,"readOnlyHint":true},` +
		`"description":"Look things up.","inputSchema":{"additionalProperties":false,"properties":{` +
		`"debug":{"type":"boolean"},"limit":{"default":3,"type":"integer"},` +
		`"q":{"description":"The query.","examples":["cats"],"minLength":1,"type":"string","x-ui":"box"}},` +
		`"required":["q"],"type":"object"},"outputSchema":{"type":"object"},"title":"Look up"}`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
}

func TestToolsKeepWhatTheyDoNotChange(t *testing.T) {
	t.Parallel()
	tr := transform.Tools(map[string]transform.ToolConfig{"find": {}})

	got := listed(t, finder(), "find", tr)

	meta, _ := json.Marshal(got["_meta"])
	if got["description"] != "Find things." || string(meta) != `{"fastmcp":{"tags":["search"]},"owner":"me"}` {
		t.Fatalf("got %v", got)
	}
}

// defsProvider serves a tool whose schema has $defs, and tools whose
// schemas a transform cannot read.
type defsProvider struct{ fastmcp.BaseProvider }

func (defsProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{
		{Name: "defs", InputSchema: json.RawMessage(`{"type":"object","properties":{"p":{"$ref":"#/$defs/P"}},"$defs":{"P":{"type":"string"}}}`)},
		{Name: "bad_ref", InputSchema: json.RawMessage(`{"type":"object","properties":{"p":{"$ref":"#/$defs/Missing"}}}`)},
		{Name: "bad_type", InputSchema: json.RawMessage(`{"type":"object","properties":{"p":{"type":5}}}`)},
		{Name: "not_object", InputSchema: json.RawMessage(`[1]`)},
		{Name: "no_marshal", InputSchema: func() {}},
		{Name: "plain", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"p": true}}},
	}, nil
}

func (defsProvider) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text(req.Params.Name + " " + string(req.Params.Arguments))}}, true, nil
}

func TestToolsTagAToolWithNoMeta(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("odd")
	s.AddProvider(described{})
	got := listed(t, s, "odd", transform.Tools(map[string]transform.ToolConfig{"odd": {Tags: []string{"x"}}}))

	if meta, _ := json.Marshal(got["_meta"]); string(meta) != `{"fastmcp":{"tags":["x"]}}` {
		t.Fatalf("got %s", meta)
	}
}

func TestToolsKeepDefsAndHideToolsTheyCannotRead(t *testing.T) {
	t.Parallel()
	configs := map[string]transform.ToolConfig{}
	for _, name := range []string{"defs", "bad_ref", "bad_type", "not_object", "no_marshal", "plain"} {
		configs[name] = transform.ToolConfig{Description: "changed"}
	}
	s := fastmcp.New("defs")
	s.AddProvider(defsProvider{})
	c := serve(t, s, transform.Tools(configs))

	names := toolNames(t, c)
	called := call(t, c, "defs", map[string]any{"p": "x"})

	if !slices.Equal(names, []string{"defs", "plain"}) || called != `defs {"p":"x"}` {
		t.Fatalf("tools %q, call %q", names, called)
	}
}

func TestToolsThatCannotApplyHideTheTool(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]transform.ToolConfig{
		"unknown argument":         {"find": {Arguments: map[string]transform.Arg{"nope": {}}}},
		"hidden required":          {"find": {Arguments: map[string]transform.Arg{"query": {Hide: true}}}},
		"two arguments, one name":  {"find": {Arguments: map[string]transform.Arg{"query": {Name: "limit"}}}},
		"default does not marshal": {"find": {Arguments: map[string]transform.Arg{"limit": {Default: func() {}}}}},
	}
	for name, configs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := serve(t, finder(), transform.Tools(configs))

			names := toolNames(t, c)
			got := call(t, c, "find", map[string]any{"query": "a"})

			if !slices.Equal(names, []string{"other"}) || !strings.Contains(got, "unknown tool") {
				t.Fatalf("tools %q, call %q", names, got)
			}
		})
	}
}

func TestAHiddenToolsNewNameReachesTheToolOfThatName(t *testing.T) {
	t.Parallel()
	tr := transform.Tools(map[string]transform.ToolConfig{"find": {Name: "other", Arguments: map[string]transform.Arg{"nope": {}}}})
	c := serve(t, finder(), tr)

	if got := call(t, c, "other", nil); got != "other" {
		t.Fatalf("got %q", got)
	}
}

func TestAHiddenToolsNewNameMayBeFree(t *testing.T) {
	t.Parallel()
	tr := transform.Tools(map[string]transform.ToolConfig{
		"find":  {Name: "renamed", Arguments: map[string]transform.Arg{"nope": {}}},
		"other": {Name: "kept"},
	})
	c := serve(t, finder(), tr)

	got := []string{call(t, c, "renamed", nil), call(t, c, "kept", nil)}

	if !strings.Contains(got[0], `unknown tool "renamed"`) || got[1] != "other" {
		t.Fatalf("got %q", got)
	}
}

func TestToolsLeaveUnknownToolsUnknown(t *testing.T) {
	t.Parallel()
	c := serve(t, finder(), transform.Tools(map[string]transform.ToolConfig{"missing": {Name: "renamed"}}))

	if got := call(t, c, "renamed", nil); !strings.Contains(got, `unknown tool "renamed"`) {
		t.Fatalf("got %q", got)
	}
}

func TestToolsPanicOnConfigsThatContradict(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]transform.ToolConfig{
		"one name for two":        {"a": {Name: "c"}, "b": {Name: "c"}},
		"a name taken by another": {"a": {}, "b": {Name: "a"}},
		"default and function":    {"a": {Arguments: map[string]transform.Arg{"x": {Default: 1, DefaultFunc: func() any { return 1 }, Hide: true}}}},
		"function not hidden":     {"a": {Arguments: map[string]transform.Arg{"x": {DefaultFunc: func() any { return 1 }}}}},
		"required with default":   {"a": {Arguments: map[string]transform.Arg{"x": {Required: true, Default: 1}}}},
		"hidden and required":     {"a": {Arguments: map[string]transform.Arg{"x": {Hide: true, Required: true}}}},
	}
	for name, configs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			transform.Tools(configs)
		})
	}
}

// otherResult is a transform whose tool answers with a result that is not
// a tool result, as an extension's might be.
type otherResult struct{ fastmcp.BaseTransform }

func (otherResult) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	tool, ok := next(ctx, name)
	tool.Call = func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) { return &mcp.ListToolsResult{}, nil }
	return tool, ok
}

func TestForwardRefusesAResultThatIsNotAToolResult(t *testing.T) {
	t.Parallel()
	s := finder()
	s.AddTransform(otherResult{})
	c := serve(t, s, transform.Tools(map[string]transform.ToolConfig{"find": {
		Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
			return forward.Call(ctx, args)
		},
	}}))

	if got := call(t, c, "find", map[string]any{"query": "a"}); got != "error: Error calling tool 'find': transform: the tool returned a *mcp.ListToolsResult, not a tool result" {
		t.Fatalf("got %q", got)
	}
}
