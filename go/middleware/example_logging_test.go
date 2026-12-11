package middleware_test

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func ExampleNewLoggingMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("logged", fastmcp.WithMiddleware(
		middleware.NewLoggingMiddleware(middleware.LoggingOptions{Methods: []string{"tools/call"}}),
	))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	fmt.Println(call(s, "echo", map[string]any{"text": "hi"}))
	// Output:
	// event=request_start method=tools/call source=client
	// event=request_success method=tools/call source=client duration_ms=<n>
	// hi
}

func ExampleLoggingMiddleware() {
	defer printLogsToConsole()()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{IncludePayloads: true})

	_, _ = m.OnMessage(context.Background(), "tools/call", echoRequest(), passThrough)
	// Output:
	// event=request_start method=tools/call source=client payload={"name":"echo","arguments":{"text":"hi"}} payload_type=CallToolParamsRaw
	// next ran for tools/call
	// event=request_success method=tools/call source=client duration_ms=<n>
}

func ExampleLoggingMiddleware_OnMessage() {
	defer printLogsToConsole()()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{})

	_, err := m.OnMessage(context.Background(), "tools/list", &mcp.ListToolsRequest{}, passThrough)
	fmt.Println(err)
	// Output:
	// event=request_start method=tools/list source=client
	// next ran for tools/list
	// event=request_success method=tools/list source=client duration_ms=<n>
	// <nil>
}

func ExampleLoggingOptions() {
	defer printLogsToConsole()()
	m := middleware.NewLoggingMiddleware(middleware.LoggingOptions{
		Level:                 slog.LevelDebug,
		Methods:               []string{"tools/call"},
		IncludePayloadLength:  true,
		EstimatePayloadTokens: true,
	})

	_, _ = m.OnMessage(context.Background(), "tools/call", echoRequest(), passThrough)
	// Output:
	// event=request_start method=tools/call source=client payload_tokens=10 payload_length=41
	// next ran for tools/call
	// event=request_success method=tools/call source=client duration_ms=<n>
}

func ExampleNewStructuredLoggingMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("logged", fastmcp.WithMiddleware(
		middleware.NewStructuredLoggingMiddleware(middleware.LoggingOptions{Methods: []string{"tools/call"}}),
	))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	fmt.Println(call(s, "echo", map[string]any{"text": "hi"}))
	// Output:
	// {"event": "request_start", "method": "tools/call", "source": "client"}
	// {"event": "request_success", "method": "tools/call", "source": "client", "duration_ms": <n>}
	// hi
}

func ExampleStructuredLoggingMiddleware() {
	defer printLogsToConsole()()
	s := echoServer(middleware.NewStructuredLoggingMiddleware(middleware.LoggingOptions{Methods: []string{"tools/call"}}))

	call(s, "echo", nil)
	// Output:
	// {"event": "request_start", "method": "tools/call", "source": "client"}
	// {"event": "request_success", "method": "tools/call", "source": "client", "duration_ms": <n>}
}

func ExampleStructuredLoggingMiddleware_OnMessage() {
	defer printLogsToConsole()()
	m := middleware.NewStructuredLoggingMiddleware(middleware.LoggingOptions{})

	_, err := m.OnMessage(context.Background(), "tools/list", &mcp.ListToolsRequest{}, passThrough)
	fmt.Println(err)
	// Output:
	// {"event": "request_start", "method": "tools/list", "source": "client"}
	// next ran for tools/list
	// {"event": "request_success", "method": "tools/list", "source": "client", "duration_ms": <n>}
	// <nil>
}
