package transform_test

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/transform"
)

type searchArgs struct {
	Q     string `json:"q" jsonschema:"The search text"`
	Limit int    `json:"limit,omitempty" default:"10"`
	Debug bool   `json:"debug,omitempty"`
}

// searchServer returns a server with one tool, search, that answers with
// the arguments it got.
func searchServer() *fastmcp.Server {
	s := fastmcp.New("search")
	fastmcp.AddTool(s, "search", func(_ context.Context, in searchArgs) (string, error) {
		return fmt.Sprintf("q=%s limit=%d debug=%v", in.Q, in.Limit, in.Debug), nil
	}, fastmcp.Description("Search the catalog."))
	return s
}

// show connects to s, prints the name and arguments of every tool, and
// calls the tool name with args.
func show(s *fastmcp.Server, name string, args any) {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()
	tools, err := c.ListTools(ctx)
	if err != nil {
		panic(err)
	}
	for _, t := range tools {
		schema, _ := t.InputSchema.(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		var params []string
		for p := range props {
			params = append(params, p)
		}
		slices.Sort(params)
		fmt.Printf("%s(%s)\n", t.Name, strings.Join(params, ", "))
	}
	res, err := c.CallToolRaw(ctx, name, args)
	if err != nil {
		panic(err)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
}

func ExampleTools() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {
			Name:        "find_products",
			Description: "Find products by name.",
			Arguments: map[string]transform.Arg{
				"q":     {Name: "query"},
				"debug": {Hide: true, Default: true},
			},
		},
	}))

	show(s, "find_products", map[string]any{"query": "lamp"})
	// Output:
	// find_products(limit, query)
	// q=lamp limit=10 debug=true
}

func ExampleToolConfig() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {
			Title:       "Product search",
			Description: "Search products.",
			Tags:        []string{"catalog"},
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		},
	}))

	show(s, "search", map[string]any{"q": "lamp"})
	// Output:
	// search(debug, limit, q)
	// q=lamp limit=10 debug=false
}

func ExampleArg() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {Arguments: map[string]transform.Arg{
			// The client must now give a limit.
			"limit": {Required: true, Description: "How many results to return."},
			// The server picks the value each call; clients never see it.
			"debug": {Hide: true, DefaultFunc: func() any { return false }},
		}},
	}))

	show(s, "search", map[string]any{"q": "lamp"})
	// Output:
	// search(limit, q)
	// invalid arguments: "limit" is required
}

func ExampleForward() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
			// args holds the arguments the client sent, by the names the
			// client sees, with defaults applied.
			if q, _ := args["q"].(string); strings.TrimSpace(q) == "" {
				return nil, fastmcp.Errorf("give a search text")
			}
			return forward.Call(ctx, args)
		}},
	}))

	show(s, "search", map[string]any{"q": " "})
	// Output:
	// search(debug, limit, q)
	// give a search text
}

func ExampleForward_Call() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {
			Arguments: map[string]transform.Arg{"q": {Name: "query"}},
			Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				// Call takes the transformed names and maps them back.
				query, _ := args["query"].(string)
				args["query"] = strings.ToLower(query)
				return forward.Call(ctx, args)
			},
		},
	}))

	show(s, "search", map[string]any{"query": "LAMP"})
	// Output:
	// search(debug, limit, query)
	// q=lamp limit=10 debug=false
}

func ExampleForward_CallRaw() {
	s := searchServer()
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"search": {
			Arguments: map[string]transform.Arg{"q": {Name: "query"}},
			Fn: func(ctx context.Context, args map[string]any, forward transform.Forward) (*fastmcp.ToolResult, error) {
				// CallRaw takes the original tool's names as they are.
				return forward.CallRaw(ctx, map[string]any{"q": args["query"], "limit": 1})
			},
		},
	}))

	show(s, "search", map[string]any{"query": "lamp"})
	// Output:
	// search(debug, limit, query)
	// q=lamp limit=1 debug=false
}

func ExamplePromptsAsTools() {
	s := fastmcp.New("prompts")
	fastmcp.AddPrompt(s, "review", func(_ context.Context, in struct {
		Code string `json:"code" jsonschema:"The code to review"`
	},
	) (string, error) {
		return "Review this code: " + in.Code, nil
	}, fastmcp.Description("Ask for a code review."))
	s.AddTransform(transform.PromptsAsTools())

	show(s, "get_prompt", map[string]any{"name": "review", "arguments": map[string]any{"code": "x := 1"}})
	// Output:
	// get_prompt(arguments, name)
	// list_prompts()
	// {
	//   "messages": [
	//     {
	//       "role": "user",
	//       "content": "Review this code: x := 1"
	//     }
	//   ]
	// }
}

func ExampleResourcesAsTools() {
	s := fastmcp.New("docs")
	fastmcp.AddResource(s, "docs://readme", func(context.Context) (string, error) { return "Read me.", nil })
	s.AddTransform(transform.ResourcesAsTools())

	show(s, "read_resource", map[string]any{"uri": "docs://readme"})
	// Output:
	// list_resources()
	// read_resource(uri)
	// Read me.
}

// toolbox returns a server with three tools to search.
func toolbox() *fastmcp.Server {
	s := fastmcp.New("toolbox")
	for name, description := range map[string]string{
		"get_weather":      "Get the weather forecast for a city.",
		"weather_alerts":   "List severe weather alerts and weather warnings.",
		"convert_currency": "Convert money between currencies.",
	} {
		fastmcp.AddTool(s, name, func(context.Context, struct{}) (string, error) { return name + " ran", nil },
			fastmcp.Description(description))
	}
	return s
}

func ExampleRegexSearch() {
	s := toolbox()
	s.AddTransform(transform.RegexSearch(transform.SearchOptions{}))

	show(s, "search_tools", map[string]any{"pattern": "currenc"})
	// Output:
	// call_tool(arguments, name)
	// search_tools(pattern)
	// [{"name":"convert_currency","description":"Convert money between currencies.","inputSchema":{"type":"object","additionalProperties":false},"outputSchema":{"type":"object","properties":{"result":{"type":"string"}},"required":["result"],"x-fastmcp-wrap-result":true},"_meta":{"fastmcp":{"tags":[]}}}]
}

func ExampleBM25Search() {
	s := toolbox()
	s.AddTransform(transform.BM25Search(transform.SearchOptions{Serialize: func(tools []*mcp.Tool) (string, error) {
		names := make([]string, len(tools))
		for i, t := range tools {
			names[i] = t.Name
		}
		return strings.Join(names, ", "), nil
	}}))

	show(s, "search_tools", map[string]any{"query": "weather warnings"})
	// Output:
	// call_tool(arguments, name)
	// search_tools(query)
	// weather_alerts, get_weather
}

func ExampleSearchOptions() {
	s := toolbox()
	s.AddTransform(transform.BM25Search(transform.SearchOptions{
		MaxResults:     1,
		AlwaysVisible:  []string{"get_weather"},
		SearchToolName: "find_tools",
		CallToolName:   "run_tool",
	}))

	show(s, "run_tool", map[string]any{"name": "convert_currency"})
	// Output:
	// find_tools(query)
	// get_weather()
	// run_tool(arguments, name)
	// convert_currency ran
}
