package middleware_test

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

type greeting struct {
	Name string `json:"name" jsonschema:"who to greet"`
}

// greet is a tool that no component of the server provides.
var greet = middleware.NewInjectedTool("greet", "Says hello.", func(_ context.Context, in greeting) (*fastmcp.ToolResult, error) {
	return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("hello " + in.Name)}}, nil
})

func ExampleNewToolInjectionMiddleware() {
	s := fastmcp.New("injected", fastmcp.WithMiddleware(middleware.NewToolInjectionMiddleware(greet)))

	fmt.Println(call(s, "greet", map[string]any{"name": "Ann"}))
	// Output: hello Ann
}

func ExampleToolInjectionMiddleware() {
	s := echoServer(middleware.NewToolInjectionMiddleware(greet))

	fmt.Println(call(s, "echo", map[string]any{"text": "still here"}))
	// Output: echo still here
}

func ExampleToolInjectionMiddleware_Tools() {
	m := middleware.NewToolInjectionMiddleware(greet)

	for _, tool := range m.Tools() {
		fmt.Println(tool.Name, "-", tool.Description)
	}
	// Output: greet - Says hello.
}

func ExampleToolInjectionMiddleware_Tool() {
	m := middleware.NewToolInjectionMiddleware(greet)

	_, found := m.Tool("greet")
	_, other := m.Tool("echo")
	fmt.Println(found, other)
	// Output: true false
}

func ExampleToolInjectionMiddleware_OnListTools() {
	m := middleware.NewToolInjectionMiddleware(greet)
	registered := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "echo"}}}

	res, _ := m.OnListTools(context.Background(), &mcp.ListToolsRequest{}, nextReturns[*mcp.ListToolsRequest](registered))
	for _, tool := range res.Tools {
		fmt.Println(tool.Name)
	}
	fmt.Println(len(registered.Tools), "tool in the list the server returned")
	// Output:
	// echo
	// greet
	// 1 tool in the list the server returned
}

func ExampleToolInjectionMiddleware_OnCallTool() {
	m := middleware.NewToolInjectionMiddleware(greet)
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "greet", Arguments: []byte(`{"name":"Bo"}`)}}

	res, _ := m.OnCallTool(context.Background(), req, nil)
	fmt.Println(firstText(res))
	// Output: hello Bo
}

func ExampleInjectedTool() {
	custom := middleware.InjectedTool{
		Tool: &mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}},
		Call: func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{fastmcp.Text("pong")}}, nil
		},
	}
	s := fastmcp.New("injected", fastmcp.WithMiddleware(middleware.NewToolInjectionMiddleware(custom)))

	fmt.Println(call(s, "ping", nil))
	// Output: pong
}

func ExampleNewInjectedTool() {
	tool := middleware.NewInjectedTool("greet", "Says hello.", func(_ context.Context, in greeting) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("hello " + in.Name)}}, nil
	})

	fmt.Println(tool.Tool.Name)
	// Output: greet
}

func ExampleToolInjectionMiddleware_InjectedTool() {
	checked := greet
	checked.Auth = []fastmcp.AuthCheck{fastmcp.RequireScopes("greet")}
	m := middleware.NewToolInjectionMiddleware(checked)

	// Outside a request there is no token, so the tool's own check hides it.
	_, served := m.InjectedTool(context.Background(), "greet")
	fmt.Println(served)
	// Output: false
}
