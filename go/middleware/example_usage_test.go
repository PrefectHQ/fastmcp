package middleware_test

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// printUsage is a recorder that prints what happened, without the
// duration, which changes from run to run.
var printUsage = middleware.UsageRecorderFunc(func(_ context.Context, u middleware.Usage) {
	fmt.Printf("%s %s error=%q\n", u.Method, u.Name, u.ErrorType)
})

func ExampleNewUsageMiddleware() {
	s := fastmcp.New("metered", fastmcp.WithMiddleware(
		middleware.NewUsageMiddleware(middleware.UsageOptions{
			Recorder:   printUsage,
			UserIDSalt: []byte("a-secret-value"),
		}),
	))
	fastmcp.AddTool(s, "echo", func(_ context.Context, in echoIn) (string, error) { return in.Text, nil })

	call(s, "echo", map[string]any{"text": "hi"})
	// Output: tools/call echo error=""
}

func ExampleUsageMiddleware() {
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{Recorder: printUsage, UserID: middleware.UserIDOmit})
	failed := &mcp.CallToolResult{IsError: true}

	_, _ = m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](failed))
	// Output: tools/call echo error="tool_error"
}

func ExampleUsageMiddleware_OnCallTool() {
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{Recorder: printUsage, UserID: middleware.UserIDRaw})

	_, _ = m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{}))
	// Output: tools/call echo error=""
}

func ExampleUsageMiddleware_OnGetPrompt() {
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{Recorder: printUsage, UserID: middleware.UserIDOmit})
	req := &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: "greet"}}

	_, _ = m.OnGetPrompt(context.Background(), req, nextReturns[*mcp.GetPromptRequest](&mcp.GetPromptResult{}))
	// Output: prompts/get greet error=""
}

func ExampleUsageOptions() {
	opts := middleware.UsageOptions{
		Recorder:   printUsage,
		UserID:     middleware.UserIDHashed,
		UserIDSalt: []byte("a-secret-value"),
	}
	fmt.Println(opts.UserID)
	// Output: hashed
}

func ExampleUserIDMode() {
	for _, mode := range []middleware.UserIDMode{middleware.UserIDHashed, middleware.UserIDRaw, middleware.UserIDOmit} {
		fmt.Println(mode)
	}
	// Output:
	// hashed
	// raw
	// omit
}

func ExampleUserIDHashed() {
	fmt.Println(middleware.UserIDHashed)
	// Output: hashed
}

func ExampleUserIDRaw() {
	fmt.Println(middleware.UserIDRaw)
	// Output: raw
}

func ExampleUserIDOmit() {
	fmt.Println(middleware.UserIDOmit)
	// Output: omit
}

func ExampleUsage() {
	var seen middleware.Usage
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{
		Recorder: middleware.UsageRecorderFunc(func(_ context.Context, u middleware.Usage) { seen = u }),
		UserID:   middleware.UserIDOmit,
	})

	_, _ = m.OnCallTool(context.Background(), echoRequest(), func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return nil, fastmcp.Errorf("no such customer")
	})
	fmt.Println(seen.Method, seen.ErrorType, seen.StatusCode == "")
	// Output: tools/call tool_error true
}

// usageCounter counts the usages it receives.
type usageCounter struct{ count int }

func (c *usageCounter) RecordUsage(context.Context, middleware.Usage) { c.count++ }

func ExampleUsageRecorder() {
	counter := &usageCounter{}
	m := middleware.NewUsageMiddleware(middleware.UsageOptions{Recorder: counter, UserID: middleware.UserIDOmit})

	_, _ = m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{}))
	fmt.Println(counter.count)
	// Output: 1
}

func ExampleUsageRecorderFunc() {
	record := middleware.UsageRecorderFunc(func(_ context.Context, u middleware.Usage) {
		fmt.Println(u.Method, u.Name)
	})

	m := middleware.NewUsageMiddleware(middleware.UsageOptions{Recorder: record, UserID: middleware.UserIDOmit})
	_, _ = m.OnCallTool(context.Background(), echoRequest(), nextReturns[*mcp.CallToolRequest, mcp.Result](&mcp.CallToolResult{}))
	// Output: tools/call echo
}

func ExampleUsageRecorderFunc_RecordUsage() {
	record := middleware.UsageRecorderFunc(func(_ context.Context, u middleware.Usage) {
		fmt.Println(u.Method, u.Name)
	})

	record.RecordUsage(context.Background(), middleware.Usage{Method: "prompts/get", Name: "greet"})
	// Output: prompts/get greet
}
