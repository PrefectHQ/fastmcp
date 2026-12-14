package transform_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// library returns a server with prompts, resources, a template, and a
// tool named list_prompts that the synthetic one replaces.
func library() *fastmcp.Server {
	s := fastmcp.New("library")
	fastmcp.AddPrompt(s, "summarize", func(_ context.Context, in struct {
		Topic string `json:"topic" jsonschema:"What to summarize"`
	},
	) (string, error) {
		return "Summarize " + in.Topic + " & more", nil
	}, fastmcp.Description("Summarize a topic."))
	fastmcp.AddPrompt(s, "picture", func(context.Context, struct{}) ([]*mcp.PromptMessage, error) {
		return []*mcp.PromptMessage{{Role: "user", Content: &mcp.ImageContent{Data: []byte("png"), MIMEType: "image/png"}}}, nil
	})
	fastmcp.AddPrompt(s, "broken", func(context.Context, struct{}) (string, error) { return "", errors.New("prompt failed") })
	fastmcp.AddResource(s, "data://readme", func(context.Context) (string, error) { return "Read me.", nil },
		fastmcp.Description("The readme."), fastmcp.MIMEType("text/plain"))
	fastmcp.AddResource(s, "data://logo", func(context.Context) ([]byte, error) { return []byte("png"), nil })
	fastmcp.AddResource(s, "data://broken", func(context.Context) (string, error) { return "", errors.New("read failed") })
	fastmcp.AddResourceTemplate(s, "data://pages/{n}", func(_ context.Context, p struct {
		N string `json:"n"`
	},
	) (string, error) {
		return "page " + p.N, nil
	})
	fastmcp.AddTool(s, "list_prompts", func(context.Context, struct{}) (string, error) { return "mine", nil })
	return s
}

func TestPromptsAsTools(t *testing.T) {
	t.Parallel()
	c := serve(t, library(), transform.PromptsAsTools())

	cases := map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"list": {"list_prompts", nil, `"name": "summarize",
    "description": "Summarize a topic.",
    "arguments": [
      {
        "name": "topic",
        "description": "What to summarize",
        "required": true
      }
    ]`},
		"get": {"get_prompt", map[string]any{"name": "summarize", "arguments": map[string]any{"topic": "Go"}}, `{
  "messages": [
    {
      "role": "user",
      "content": "Summarize Go & more"
    }
  ]
}`},
		"get with a value that is not a string": {
			"get_prompt", map[string]any{"name": "summarize", "arguments": map[string]any{"topic": 7}}, `"content": "Summarize 7 & more"`,
		},
		"get an image":  {"get_prompt", map[string]any{"name": "picture"}, `"type": "image"`},
		"get a missing": {"get_prompt", map[string]any{"name": "missing"}, `error: unknown prompt "missing"`},
		"get a broken":  {"get_prompt", map[string]any{"name": "broken"}, "error: Error calling tool 'get_prompt': prompt failed"},
	}
	for name, c2 := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := call(t, c, c2.tool, c2.args); !strings.Contains(got, c2.want) {
				t.Fatalf("got %s\nwant %s", got, c2.want)
			}
		})
	}
}

func TestPromptsAsToolsReplacesToolsOfItsNames(t *testing.T) {
	t.Parallel()
	s := library()
	fastmcp.AddTool(s, "other", func(context.Context, struct{}) (string, error) { return "other", nil })
	c := serve(t, s, transform.PromptsAsTools())

	names := toolNames(t, c)
	other := call(t, c, "other", nil)

	if !slices.Equal(names, []string{"get_prompt", "list_prompts", "other"}) || other != "other" {
		t.Fatalf("tools %q, other %q", names, other)
	}
}

func TestResourcesAsTools(t *testing.T) {
	t.Parallel()
	c := serve(t, library(), transform.ResourcesAsTools())

	cases := map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"list": {"list_resources", nil, `{
    "uri": "data://readme",
    "name": "data://readme",
    "description": "The readme.",
    "mime_type": "text/plain"
  },
  {
    "uri_template": "data://pages/{n}",
    "name": "data://pages/{n}",
    "description": null
  }`},
		"read":          {"read_resource", map[string]any{"uri": "data://readme"}, "Read me."},
		"read a page":   {"read_resource", map[string]any{"uri": "data://pages/2"}, "page 2"},
		"read a blob":   {"read_resource", map[string]any{"uri": "data://logo"}, "cG5n"},
		"read missing":  {"read_resource", map[string]any{"uri": "data://missing"}, `error: unknown resource "data://missing"`},
		"read a broken": {"read_resource", map[string]any{"uri": "data://broken"}, "error: Error calling tool 'read_resource': read failed"},
	}
	for name, c2 := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := call(t, c, c2.tool, c2.args); !strings.Contains(got, c2.want) {
				t.Fatalf("got %s\nwant %s", got, c2.want)
			}
		})
	}
}

// twoParts serves a resource with two contents.
type twoParts struct{ fastmcp.BaseProvider }

func (twoParts) ReadResource(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
		{URI: req.Params.URI, Text: "one", MIMEType: "text/plain"},
		{URI: req.Params.URI, Blob: []byte("two")},
	}}, true, nil
}

func TestResourcesAsToolsReadsSeveralContents(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("parts")
	s.AddProvider(twoParts{})
	c := serve(t, s, transform.ResourcesAsTools())

	got := call(t, c, "read_resource", map[string]any{"uri": "parts://x"})

	if want := `[{"content":"one","mime_type":"text/plain"},{"content":"dHdv","mime_type":null}]`; got != want {
		t.Fatalf("got %s", got)
	}
}

func TestCatalogToolsFailWhenTheirListFails(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		method, tool string
		transform    fastmcp.Transform
		args         map[string]any
	}{
		"prompts":   {"prompts/list", "list_prompts", transform.PromptsAsTools(), nil},
		"resources": {"resources/list", "list_resources", transform.ResourcesAsTools(), nil},
		"templates": {"resources/templates/list", "list_resources", transform.ResourcesAsTools(), nil},
		"regex":     {"tools/list", "search_tools", transform.RegexSearch(transform.SearchOptions{}), map[string]any{"pattern": "x"}},
		"call":      {"tools/list", "call_tool", transform.RegexSearch(transform.SearchOptions{}), map[string]any{"name": "x"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := library()
			s.AddMiddleware(refusing{method: c.method})
			cl := serve(t, s, c.transform)

			got := call(t, cl, c.tool, c.args)

			if !strings.HasPrefix(got, "error: Error calling tool '"+c.tool+"': refused "+c.method) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// searchable returns a server with tools to search, one for an app's
// page only, and one named as the search tool.
func searchable() *fastmcp.Server {
	s := fastmcp.New("tools")
	type amount struct {
		Amount float64 `json:"amount" jsonschema:"How much money"`
	}
	fastmcp.AddTool(s, "convert_currency", func(context.Context, amount) (string, error) { return "converted", nil },
		fastmcp.Description("Convert money between currencies."))
	fastmcp.AddTool(s, "get_weather", func(context.Context, struct{}) (string, error) { return "sunny", nil },
		fastmcp.Description("Weather forecast for a city."))
	fastmcp.AddTool(s, "weather_alerts", func(context.Context, struct{}) (string, error) { return "none", nil },
		fastmcp.Description("Severe weather alerts, weather warnings."))
	fastmcp.AddTool(s, "page", func(context.Context, struct{}) (string, error) { return "page", nil },
		fastmcp.App(fastmcp.AppConfig{Visibility: []fastmcp.AppVisibility{fastmcp.VisibleToApp}}))
	fastmcp.AddTool(s, "search_tools", func(context.Context, struct{}) (string, error) { return "own", nil })
	return s
}

// names returns the names in a search's JSON answer, or the answer.
func names(answer string) string {
	var out []string
	for _, part := range strings.Split(answer, `"name":"`)[1:] {
		name, _, _ := strings.Cut(part, `"`)
		out = append(out, name)
	}
	if out == nil {
		return answer
	}
	return strings.Join(out, ",")
}
