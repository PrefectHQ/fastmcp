package main

import (
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestVersionSelection(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	total, err := client.CallToolAs[int](t.Context(), c, "calculate", map[string]int{"x": 1, "y": 2, "z": 3})
	if err != nil || total != 6 {
		t.Fatalf("got %d, %v", total, err)
	}
	params := &mcp.CallToolParams{Name: "charge", Arguments: map[string]int{"amount": 10}}
	params.Meta = mcp.Meta{"fastmcp": map[string]any{"version": "1.0"}}
	res, err := c.Session().CallTool(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "USD") {
		t.Fatalf("got %v", res.Content)
	}
}

func TestVersionFilter(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, versioned("2.0"))
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{}
	for _, tool := range tools {
		versions[tool.Name] = fastmcp.ComponentVersion(tool.Meta)
	}
	if versions["charge"] != "1.1" || versions["calculate"] != "1.0" {
		t.Fatalf("got %v", versions)
	}
}
