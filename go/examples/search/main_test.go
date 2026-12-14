package main

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestDiscovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ mode, key, query string }{{"regex", "pattern", "multiply"}, {"bm25", "query", "multiply numbers"}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			c := fastmcptest.Connect(t, toolbox(tc.mode))
			res, err := c.CallTool(t.Context(), "search_tools", map[string]string{tc.key: tc.query})
			if err != nil {
				t.Fatal(err)
			}
			text, ok := res.Content[0].(*mcp.TextContent)
			if !ok || !strings.Contains(text.Text, "multiply") {
				t.Fatalf("got %v", res.Content)
			}
			product, err := client.CallToolAs[float64](t.Context(), c, "call_tool", map[string]any{"name": "multiply", "arguments": map[string]int{"x": 3, "y": 4}})
			if err != nil || product != 12 {
				t.Fatalf("got %v, %v", product, err)
			}
		})
	}
}
