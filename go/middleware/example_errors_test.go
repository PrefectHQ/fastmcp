package middleware_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func ExampleNewErrorHandlingMiddleware() {
	defer printLogsToConsole()()

	s := fastmcp.New("handled", fastmcp.WithMiddleware(
		middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{}),
	))
	fastmcp.AddTool(s, "lookup", func(context.Context, struct{}) (string, error) {
		return "", fmt.Errorf("lookup: %w", fs.ErrPermission)
	})

	fmt.Println(call(s, "lookup", nil))
	// Output:
	// Error in tools/call: *errors.errorString: lookup: permission denied
	// error: calling "tools/call": Permission denied: lookup: permission denied
}

func ExampleErrorHandlingMiddleware() {
	defer printLogsToConsole()()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{ErrorDetails: true})
	missing := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, fmt.Errorf("%w: file:///a", fastmcp.ErrNotFound)
	}

	_, err := m.OnMessage(context.Background(), "resources/read", &mcp.ReadResourceRequest{}, missing)
	fmt.Println(err)
	// Output:
	// Error in resources/read: *errors.errorString: not found: file:///a
	// Resource not found: not found: file:///a
}

func ExampleErrorHandlingMiddleware_OnMessage() {
	defer printLogsToConsole()()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{})
	failing := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, context.DeadlineExceeded
	}

	_, err := m.OnMessage(context.Background(), "tools/call", echoRequest(), failing)
	var rpc *jsonrpc.Error
	fmt.Println(errors.As(err, &rpc), rpc.Code, rpc.Message)
	// Output:
	// Error in tools/call: context.deadlineExceededError: context deadline exceeded
	// true -32000 Request timeout: context deadline exceeded
}

func ExampleErrorHandlingMiddleware_ErrorStats() {
	defer printLogsToConsole()()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{KeepErrors: true})
	failing := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, &net.DNSError{Name: "db", Err: "no such host"}
	}

	_, _ = m.OnMessage(context.Background(), "tools/call", echoRequest(), failing)
	_, _ = m.OnMessage(context.Background(), "tools/call", echoRequest(), failing)

	fmt.Println(m.ErrorStats())
	// Output:
	// Error in tools/call: *net.DNSError: lookup db: no such host
	// Error in tools/call: *net.DNSError: lookup db: no such host
	// map[*net.DNSError:tools/call:2]
}

func ExampleErrorHandlingOptions() {
	defer printLogsToConsole()()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{
		KeepErrors: true,
		Callback: func(err error, method string) {
			fmt.Println("callback:", method, err)
		},
	})
	failing := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return nil, errors.New("disk full")
	}

	_, err := m.OnMessage(context.Background(), "tools/call", echoRequest(), failing)
	fmt.Println(err)
	// Output:
	// Error in tools/call: *errors.errorString: disk full
	// callback: tools/call disk full
	// disk full
}

func ExampleNewRetryMiddleware() {
	defer printLogsToConsole()()

	attempts := 0
	s := fastmcp.New("retried", fastmcp.WithMiddleware(
		middleware.NewRetryMiddleware(middleware.RetryOptions{BaseDelay: time.Millisecond}),
	))
	fastmcp.AddTool(s, "fetch", func(context.Context, struct{}) (string, error) {
		attempts++
		if attempts == 1 {
			return "", fmt.Errorf("fetch: %w", &net.DNSError{IsTimeout: true})
		}
		return "fetched", nil
	})

	fmt.Println(call(s, "fetch", nil))
	// Output:
	// Request tools/call failed (attempt 1/4): fetch: lookup : . Retrying in <n>ms...
	// fetched
}

func ExampleRetryMiddleware() {
	defer printLogsToConsole()()
	m := middleware.NewRetryMiddleware(middleware.RetryOptions{MaxRetries: 1, BaseDelay: time.Millisecond})
	failing := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		fmt.Println("attempt")
		return nil, context.DeadlineExceeded
	}

	_, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), failing)
	fmt.Println(err)
	// Output:
	// attempt
	// Request tools/call failed (attempt 1/2): context deadline exceeded. Retrying in <n>ms...
	// attempt
	// context deadline exceeded
}

func ExampleRetryMiddleware_OnRequest() {
	defer printLogsToConsole()()
	m := middleware.NewRetryMiddleware(middleware.RetryOptions{
		BaseDelay: time.Millisecond,
		Retry:     func(err error) bool { return errors.Is(err, fs.ErrNotExist) },
	})
	attempts := 0
	flaky := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		attempts++
		if attempts < 3 {
			return nil, fs.ErrNotExist
		}
		return &mcp.CallToolResult{}, nil
	}

	_, err := m.OnRequest(context.Background(), "tools/call", echoRequest(), flaky)
	fmt.Println(attempts, err)
	// Output:
	// Request tools/call failed (attempt 1/4): file does not exist. Retrying in <n>ms...
	// Request tools/call failed (attempt 2/4): file does not exist. Retrying in <n>ms...
	// 3 <nil>
}

func ExampleRetryOptions() {
	opts := middleware.RetryOptions{
		MaxRetries:        5,
		BaseDelay:         500 * time.Millisecond,
		MaxDelay:          10 * time.Second,
		BackoffMultiplier: 3,
		Retry:             middleware.IsTransient,
	}
	fmt.Println(opts.MaxRetries, opts.BaseDelay, opts.MaxDelay, opts.BackoffMultiplier)
	// Output: 5 500ms 10s 3
}

func ExampleIsTransient() {
	fmt.Println(middleware.IsTransient(context.DeadlineExceeded))
	fmt.Println(middleware.IsTransient(&net.DNSError{IsTimeout: true}))
	fmt.Println(middleware.IsTransient(errors.New("bad input")))
	// Output:
	// true
	// true
	// false
}
