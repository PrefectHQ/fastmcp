package middleware_test

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func ExampleNewToolTimeoutMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("timed", fastmcp.WithMiddleware(
		middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{
			Tools: map[string]time.Duration{"slow": 10 * time.Millisecond},
		}),
	))
	fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})

	fmt.Println(call(s, "slow", nil))
	// Output:
	// Tool 'slow' timed out after <n>ms
	// error: Tool 'slow' execution timed out after 0.01s
}

func ExampleToolTimeoutMiddleware() {
	m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Default: time.Minute})

	res, err := m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{}))
	fmt.Println(res != nil, err)
	// Output: true <nil>
}

func ExampleToolTimeoutMiddleware_OnCallTool() {
	defer printLogsToConsole()()
	m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Default: 5 * time.Millisecond})
	stuck := func(ctx context.Context, _ *mcp.CallToolRequest) (mcp.Result, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	_, err := m.OnCallTool(context.Background(), echoRequest(), stuck)
	fmt.Println(err)
	// Output:
	// Tool 'echo' timed out after <n>ms
	// Tool 'echo' execution timed out after 0.005s
}

func ExampleToolTimeoutOptions() {
	opts := middleware.ToolTimeoutOptions{
		Default: 30 * time.Second,
		Tools:   map[string]time.Duration{"report": 5 * time.Minute, "ping": 0},
	}
	fmt.Println(opts.Default, opts.Tools["report"], opts.Tools["ping"])
	// Output: 30s 5m0s 0s
}
