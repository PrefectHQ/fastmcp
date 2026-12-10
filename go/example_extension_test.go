package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// auditExtension counts tool calls and serves the count at audit/count.
// Tool calls run concurrently, so the count is atomic.
type auditExtension struct {
	fastmcp.BaseExtension
	calls atomic.Int64
}

func (*auditExtension) Identifier() string { return "com.example/audit" }

func (*auditExtension) Settings() map[string]any { return map[string]any{"version": 1} }

func (a *auditExtension) Methods() []fastmcp.Method {
	return []fastmcp.Method{fastmcp.CustomMethod("audit/count", a.count)}
}

type countParams struct{ mcp.ParamsBase }

type countResult struct {
	mcp.ResultBase
	Calls int64 `json:"calls"`
}

func (a *auditExtension) count(context.Context, *countParams) (*countResult, error) {
	return &countResult{Calls: a.calls.Load()}, nil
}

func (a *auditExtension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	a.calls.Add(1)
	return next(ctx, req)
}

func ExampleExtension() {
	audit := &auditExtension{}
	s := fastmcp.New("audited", fastmcp.WithExtension(audit))
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "ping", nil); err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Session().InitializeResult().Capabilities.Extensions["com.example/audit"])
	fmt.Println(audit.calls.Load())
	_ = c.Close()
	// Output:
	// map[version:1]
	// 1
}

func ExampleWithExtension() {
	s := fastmcp.New("audited", fastmcp.WithExtension(&auditExtension{}))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_, ok := c.Session().InitializeResult().Capabilities.Extensions["com.example/audit"]
	fmt.Println(ok)
	_ = c.Close()
	// Output: true
}

func ExampleCustomMethod() {
	audit := &auditExtension{}
	audit.calls.Store(3)
	s := fastmcp.New("audited", fastmcp.WithExtension(audit))

	sdk := mcp.NewClient(&mcp.Implementation{Name: "auditor", Version: "1.0.0"}, nil)
	if err := mcp.AddSendingCustomMethod[*countParams, *countResult](sdk, "audit/count"); err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	cs, err := sdk.Connect(ctx, s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		log.Fatal(err)
	}
	res, err := mcp.CallCustomMethod[*countParams, *countResult](ctx, cs, "audit/count", &countParams{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Calls)
	_ = cs.Close()
	// Output: 3
}

func ExampleMethod() {
	methods := (&auditExtension{}).Methods()
	fmt.Println(len(methods))
	// Output: 1
}

func ExampleToolCallHandler() {
	var next fastmcp.ToolCallHandler = func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "from the tool"}}}, nil
	}

	res, _ := (&auditExtension{}).InterceptToolCall(context.Background(), &mcp.CallToolRequest{}, next)
	result, _ := res.(*mcp.CallToolResult)
	text, _ := result.Content[0].(*mcp.TextContent)
	fmt.Println(text.Text)
	// Output: from the tool
}

// workerExtension starts a worker with the server and stops it after.
type workerExtension struct {
	fastmcp.BaseExtension
}

func (workerExtension) Identifier() string { return "com.example/worker" }

func (workerExtension) Start(context.Context) error {
	fmt.Println("worker started")
	return nil
}

func (workerExtension) Stop(context.Context) error {
	fmt.Println("worker stopped")
	return nil
}

func ExampleServer_Start() {
	s := fastmcp.New("worker", fastmcp.WithExtension(workerExtension{}))
	ctx := context.Background()

	// A program that serves s.Handler() or s.InMemory() itself starts
	// and stops the extensions around serving; Run does this on its own.
	if err := s.Start(ctx); err != nil {
		log.Fatal(err)
	}
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	if err := s.Shutdown(ctx); err != nil {
		log.Fatal(err)
	}
	// Output:
	// worker started
	// worker stopped
}

func ExampleServer_Shutdown() {
	s := fastmcp.New("worker", fastmcp.WithExtension(workerExtension{}))
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		log.Fatal(err)
	}

	fmt.Println(s.Shutdown(ctx))
	fmt.Println(s.Shutdown(ctx))
	// Output:
	// worker started
	// worker stopped
	// <nil>
	// <nil>
}

// minimalExtension declares a capability and nothing else.
type minimalExtension struct{ fastmcp.BaseExtension }

func (minimalExtension) Identifier() string { return "com.example/minimal" }

func ExampleBaseExtension() {
	s := fastmcp.New("minimal", fastmcp.WithExtension(minimalExtension{}))

	c, err := client.Connect(context.Background(), s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Session().InitializeResult().Capabilities.Extensions)
	_ = c.Close()
	// Output: map[com.example/minimal:map[]]
}

func ExampleBaseExtension_Settings() {
	fmt.Println(minimalExtension{}.Settings() == nil)
	// Output: true
}

func ExampleBaseExtension_Methods() {
	fmt.Println(len(minimalExtension{}.Methods()))
	// Output: 0
}

func ExampleBaseExtension_InterceptToolCall() {
	next := func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		fmt.Println("the tool ran")
		return &mcp.CallToolResult{}, nil
	}

	_, err := minimalExtension{}.InterceptToolCall(context.Background(), &mcp.CallToolRequest{}, next)
	fmt.Println(err)
	// Output:
	// the tool ran
	// <nil>
}

func ExampleBaseExtension_Start() {
	fmt.Println(minimalExtension{}.Start(context.Background()))
	// Output: <nil>
}

func ExampleBaseExtension_Stop() {
	fmt.Println(minimalExtension{}.Stop(context.Background()))
	// Output: <nil>
}
