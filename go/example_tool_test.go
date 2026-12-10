package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type AddArgs struct {
	A int `json:"a" jsonschema:"The first number"`
	B int `json:"b,omitempty" jsonschema:"The second number" default:"1"`
}

type Sum struct {
	Sum int `json:"sum"`
}

func ExampleAddTool() {
	s := fastmcp.New("calculator")
	fastmcp.AddTool(s, "add", func(_ context.Context, in AddArgs) (Sum, error) {
		return Sum{Sum: in.A + in.B}, nil
	}, fastmcp.Description("Add two numbers."), fastmcp.ReadOnly())

	ctx := context.Background()
	c := mcp.NewClient(&mcp.Implementation{Name: "example", Version: "0"}, nil)
	cs, err := c.Connect(ctx, s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		log.Fatal(err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "add", Arguments: map[string]any{"a": 2}})
	_ = cs.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.StructuredContent)
	// Output: map[sum:3]
}
