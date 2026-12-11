package middleware_test

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func ExampleNewTimingMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("timed", fastmcp.WithMiddleware(middleware.NewTimingMiddleware(middleware.TimingOptions{})))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	call(s, "echo", nil)
	// Output:
	// Request server/discover completed in <n>ms
	// Request tools/call completed in <n>ms
}

func ExampleTimingMiddleware() {
	defer printLogsToConsole()()
	m := middleware.NewTimingMiddleware(middleware.TimingOptions{})

	_, _ = m.OnRequest(context.Background(), "tools/list", &mcp.ListToolsRequest{}, passThrough)
	// Output:
	// next ran for tools/list
	// Request tools/list completed in <n>ms
}

func ExampleTimingMiddleware_OnRequest() {
	defer printLogsToConsole()()
	m := middleware.NewTimingMiddleware(middleware.TimingOptions{})
	failing := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, fastmcp.Errorf("backend down")
	}

	_, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), failing)
	fmt.Println(err)
	// Output:
	// Request tools/call failed after <n>ms: backend down
	// backend down
}

func ExampleTimingOptions() {
	defer printLogsToConsole()()
	m := middleware.NewTimingMiddleware(middleware.TimingOptions{
		Logger:       slog.New(consoleHandler{}),
		Level:        slog.LevelDebug,
		ErrorDetails: true,
	})

	_, _ = m.OnRequest(context.Background(), "tools/list", &mcp.ListToolsRequest{}, passThrough)
	// Output:
	// next ran for tools/list
	// Request tools/list completed in <n>ms
}

func ExampleNewDetailedTimingMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("timed", fastmcp.WithMiddleware(middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	call(s, "echo", nil)
	// Output:
	// Tool 'echo' completed in <n>ms
}

func ExampleDetailedTimingMiddleware() {
	defer printLogsToConsole()()
	s := echoServer(middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{}))
	fastmcp.AddResource(s, "file:///readme", func(context.Context) (string, error) { return "read me", nil })
	c, _ := client.Connect(context.Background(), s.InMemory())
	defer func() { _ = c.Close() }()

	_, _ = c.ListTools(context.Background())
	_, _ = c.ReadResource(context.Background(), "file:///readme")
	// Output:
	// List tools completed in <n>ms
	// Resource 'file:///readme' completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnCallTool() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})

	_, _ = m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{}))
	// Output: Tool 'echo' completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnReadResource() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})
	req := &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "file:///a"}}

	_, _ = m.OnReadResource(context.Background(), req, nextReturns[*mcp.ReadResourceRequest](&mcp.ReadResourceResult{}))
	// Output: Resource 'file:///a' completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnGetPrompt() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})
	req := &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "greet"}}

	_, _ = m.OnGetPrompt(context.Background(), req, nextReturns[*mcp.GetPromptRequest](&mcp.GetPromptResult{}))
	// Output: Prompt 'greet' completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnListTools() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})

	_, _ = m.OnListTools(context.Background(), &mcp.ListToolsRequest{}, nextReturns[*mcp.ListToolsRequest](&mcp.ListToolsResult{}))
	// Output: List tools completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnListResources() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})

	_, _ = m.OnListResources(context.Background(), &mcp.ListResourcesRequest{}, nextReturns[*mcp.ListResourcesRequest](&mcp.ListResourcesResult{}))
	// Output: List resources completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnListResourceTemplates() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})

	_, _ = m.OnListResourceTemplates(context.Background(), &mcp.ListResourceTemplatesRequest{}, nextReturns[*mcp.ListResourceTemplatesRequest](&mcp.ListResourceTemplatesResult{}))
	// Output: List resource templates completed in <n>ms
}

func ExampleDetailedTimingMiddleware_OnListPrompts() {
	defer printLogsToConsole()()
	m := middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})

	_, _ = m.OnListPrompts(context.Background(), &mcp.ListPromptsRequest{}, nextReturns[*mcp.ListPromptsRequest](&mcp.ListPromptsResult{}))
	// Output: List prompts completed in <n>ms
}
