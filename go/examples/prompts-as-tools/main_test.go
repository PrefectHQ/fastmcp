package main

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestPrompt(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.CallTool(t.Context(), "get_prompt", map[string]any{"name": "explain_concept", "arguments": map[string]any{"concept": "closures"}})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "closures") {
		t.Fatalf("got %v", res.Content)
	}
}
