package client_test

import (
	"context"
	"fmt"
	"log"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleConnect() {
	s := fastmcp.New("greeter")
	s.MCP().AddTool(&mcp.Tool{Name: "greet", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Hello!"}}}, nil
		})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}

	greeting, err := client.CallToolAs[string](ctx, c, "greet", nil)
	fmt.Println(c.ProtocolVersion(), greeting, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 2026-07-28 Hello! <nil>
}
