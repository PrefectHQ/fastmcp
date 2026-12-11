package middleware_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func ExampleNewResponseLimitingMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("limited", fastmcp.WithMiddleware(
		middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{MaxSize: 200}),
	))
	fastmcp.AddTool(s, "dump", func(context.Context, struct{}) (string, error) {
		return strings.Repeat("log line\n", 100), nil
	})

	text := call(s, "dump", nil)
	fmt.Println(len(text) < 200, strings.HasSuffix(text, "[Response truncated due to size limit]"))
	// Output:
	// Tool response exceeds size limit, truncating
	// true true
}

func ExampleResponseLimitingMiddleware() {
	defer printLogsToConsole()()
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{MaxSize: 100, TruncationSuffix: " [cut]"})
	next := nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("a", 500)}},
	})

	res, _ := m.OnCallTool(context.Background(), echoRequest(), next)
	text := firstText(res)
	fmt.Println(len(text), strings.HasSuffix(text, " [cut]"))
	// Output:
	// Tool response exceeds size limit, truncating
	// 61 true
}

func ExampleResponseLimitingMiddleware_OnCallTool() {
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{MaxSize: 100})
	small := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "small"}}}

	res, _ := m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](small))
	fmt.Println(res == small)
	// Output: true
}

func ExampleResponseLimitingMiddleware_OnListTools() {
	m := middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{Tools: []string{"report"}})
	listed := &mcp.ListToolsResult{Tools: []*mcp.Tool{
		{Name: "report", OutputSchema: map[string]any{"type": "object"}},
		{Name: "lookup", OutputSchema: map[string]any{"type": "object"}},
	}}

	res, _ := m.OnListTools(context.Background(), &mcp.ListToolsRequest{}, nextReturns[*mcp.ListToolsRequest](listed))
	for _, tool := range res.Tools {
		fmt.Println(tool.Name, tool.OutputSchema != nil)
	}
	// Output:
	// report false
	// lookup true
}

func ExampleResponseLimitingOptions() {
	opts := middleware.ResponseLimitingOptions{
		MaxSize:          500_000,
		TruncationSuffix: "\n[truncated]",
		Tools:            []string{"search", "fetch_data"},
	}
	fmt.Println(opts.MaxSize, opts.Tools)
	// Output: 500000 [search fetch_data]
}
