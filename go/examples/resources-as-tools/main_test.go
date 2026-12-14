package main

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestResource(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.CallTool(t.Context(), "read_resource", map[string]any{"uri": "user://42/profile"})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "user42@example.com") {
		t.Fatalf("got %v", res.Content)
	}
}
