package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http/httptest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// printedTelemetry prints each tools/call it sees, around the whole
// request and where the server routes it.
type printedTelemetry struct{}

func (printedTelemetry) Request(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	if method == "tools/call" {
		fmt.Println("request", s.Name(), method)
	}
	return res, err
}

func (printedTelemetry) Route(ctx context.Context, s *fastmcp.Server, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	if method == "tools/call" {
		fmt.Println("route", s.Name(), method)
	}
	return res, err
}

func ExampleTelemetry() {
	s := fastmcp.New("traced", fastmcp.WithTelemetry(printedTelemetry{}))
	fastmcp.AddTool(s, "ping", func(context.Context, struct{}) (string, error) { return "pong", nil })

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "ping", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	// Output:
	// route traced tools/call
	// request traced tools/call
}

func ExampleServer_Name() {
	s := fastmcp.New("weather")
	fmt.Println(s.Name())
	// Output: weather
}

func ExampleWithTelemetry() {
	parent := fastmcp.New("gateway", fastmcp.WithTelemetry(printedTelemetry{}))
	child := fastmcp.New("weather")
	fastmcp.AddTool(child, "forecast", func(context.Context, struct{}) (string, error) { return "Sunny", nil })
	parent.Mount(child)

	ctx := context.Background()
	c, err := client.Connect(ctx, parent.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "forecast", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	// Output:
	// route weather tools/call
	// route gateway tools/call
	// request gateway tools/call
}

func ExampleHTTPVersion() {
	s := fastmcp.New("versioned")
	fastmcp.AddTool(s, "version", func(ctx context.Context, _ struct{}) (string, error) {
		return "HTTP " + fastmcp.HTTPVersion(ctx), nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(web.Client())))
	if err != nil {
		panic(err)
	}
	fmt.Println(client.CallToolAs[string](ctx, c, "version", nil))
	_ = c.Close()
	// Output: HTTP 1.1 <nil>
}

func ExampleServer_ErrorResponse() {
	s := fastmcp.New("vault", fastmcp.WithMaskErrorDetails())
	failed := fastmcp.Errorf("the vault is sealed")

	res, err := s.ErrorResponse(&mcp.CallToolRequest{}, failed)
	if tool, ok := res.(*mcp.CallToolResult); ok {
		text, _ := tool.Content[0].(*mcp.TextContent)
		fmt.Println(tool.IsError, text.Text, err)
	}

	_, err = s.ErrorResponse(&mcp.ReadResourceRequest{}, errors.New("disk full at /var/secret"))
	fmt.Println(err)
	// Output:
	// true the vault is sealed <nil>
	// Internal server error
}
