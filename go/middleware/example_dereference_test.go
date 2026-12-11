package middleware_test

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

func ExampleNewDereferenceRefsMiddleware() {
	s := fastmcp.New("flat", fastmcp.WithMiddleware(middleware.NewDereferenceRefsMiddleware()))

	fmt.Println(s != nil)
	// Output: true
}

func ExampleDereferenceRefsMiddleware() {
	m := middleware.NewDereferenceRefsMiddleware()
	schema := map[string]any{
		"$defs":      map[string]any{"Color": map[string]any{"type": "string", "enum": []any{"red", "blue"}}},
		"properties": map[string]any{"color": map[string]any{"$ref": "#/$defs/Color", "default": "red"}},
	}
	listed := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "paint", InputSchema: schema}}}

	res, _ := m.OnListTools(context.Background(), &mcp.ListToolsRequest{}, nextReturns[*mcp.ListToolsRequest](listed))
	out, _ := json.Marshal(res.Tools[0].InputSchema)
	fmt.Println(string(out))
	// Output: {"properties":{"color":{"default":"red","enum":["red","blue"],"type":"string"}}}
}

func ExampleDereferenceRefsMiddleware_OnListTools() {
	m := middleware.NewDereferenceRefsMiddleware()
	plain := &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "ping", InputSchema: map[string]any{"type": "object"}}}}

	res, _ := m.OnListTools(context.Background(), &mcp.ListToolsRequest{}, nextReturns[*mcp.ListToolsRequest](plain))
	fmt.Println(res == plain)
	// Output: true
}
