package middleware_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// tryRequests sends n tools/call requests through m and prints how many it
// admitted.
func tryRequests(m interface {
	OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
}, n int,
) {
	admitted := 0
	for range n {
		if _, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return nil, nil
		}); err == nil {
			admitted++
		}
	}
	fmt.Println("admitted", admitted, "of", n)
}

func ExampleNewRateLimitingMiddleware() {
	s := fastmcp.New("limited", fastmcp.WithMiddleware(
		middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{
			RequestsPerSecond: 5,
			Burst:             10,
		}),
	))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	fmt.Println(call(s, "echo", map[string]any{"text": "hi"}))
	// Output: hi
}

func ExampleRateLimitingMiddleware() {
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.001, Burst: 3})

	tryRequests(m, 5)
	// Output: admitted 3 of 5
}

func ExampleRateLimitingMiddleware_OnRequest() {
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.001, Burst: 1, Global: true})
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, nil }

	_, first := m.OnRequest(context.Background(), "tools/call", echoRequest(), next)
	_, second := m.OnRequest(context.Background(), "tools/call", echoRequest(), next)
	fmt.Println(first, second)
	// Output: <nil> Global rate limit exceeded
}

func ExampleRateLimitingOptions() {
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{
		RequestsPerSecond: 0.001,
		Burst:             1,
		ClientID: func(_ context.Context, _ string, req mcp.Request) string {
			return toolName(req)
		},
	})
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, nil }
	request := func(tool string) *mcp.CallToolRequest {
		return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: tool}}
	}

	_, ann := m.OnRequest(context.Background(), "tools/call", request("ann"), next)
	_, bob := m.OnRequest(context.Background(), "tools/call", request("bob"), next)
	_, annAgain := m.OnRequest(context.Background(), "tools/call", request("ann"), next)
	fmt.Println(ann, bob, annAgain)
	// Output: <nil> <nil> Rate limit exceeded for client: ann
}

func ExampleClientID() {
	var byClient middleware.ClientID = func(ctx context.Context, _ string, _ mcp.Request) string {
		if token, ok := fastmcp.AccessToken(ctx); ok {
			return token.ClientID
		}
		return "anonymous"
	}

	fmt.Println(byClient(context.Background(), "tools/call", nil))
	// Output: anonymous
}

func ExampleRateLimitError() {
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.001, Burst: 1, Global: true})
	tryRequests(m, 1)

	_, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), nil)
	var limited *middleware.RateLimitError
	var rpc *jsonrpc.Error
	fmt.Println(errors.As(err, &limited), errors.As(err, &rpc), rpc.Code)
	// Output:
	// admitted 1 of 1
	// true true -32000
}

func ExampleRateLimitError_Error() {
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.001, Burst: 1, Global: true})
	tryRequests(m, 1)

	_, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), nil)
	fmt.Println(err.Error())
	// Output:
	// admitted 1 of 1
	// Global rate limit exceeded
}

func ExampleRateLimitError_Unwrap() {
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.001, Burst: 1, Global: true})
	tryRequests(m, 1)

	_, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), nil)
	limited, _ := errors.AsType[*middleware.RateLimitError](err)
	fmt.Println(limited.Unwrap())
	// Output:
	// admitted 1 of 1
	// Global rate limit exceeded
}

func ExampleNewSlidingWindowRateLimitingMiddleware() {
	s := fastmcp.New("limited", fastmcp.WithMiddleware(
		middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{
			MaxRequests: 100,
			Window:      time.Minute,
		}),
	))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	fmt.Println(call(s, "echo", map[string]any{"text": "hi"}))
	// Output: hi
}

func ExampleSlidingWindowRateLimitingMiddleware() {
	m := middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{MaxRequests: 2})

	tryRequests(m, 4)
	// Output: admitted 2 of 4
}

func ExampleSlidingWindowRateLimitingMiddleware_OnRequest() {
	m := middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{MaxRequests: 1, Window: time.Hour})
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) { return nil, nil }

	_, first := m.OnRequest(context.Background(), "tools/call", echoRequest(), next)
	_, second := m.OnRequest(context.Background(), "tools/call", echoRequest(), next)
	fmt.Println(first, second)
	// Output: <nil> Rate limit exceeded: 1 requests per 1h0m0s for client: global
}

func ExampleSlidingWindowRateLimitingOptions() {
	opts := middleware.SlidingWindowRateLimitingOptions{MaxRequests: 100, Window: 10 * time.Minute}
	fmt.Println(opts.MaxRequests, opts.Window)
	// Output: 100 10m0s
}
