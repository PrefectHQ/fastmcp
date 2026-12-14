package main

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestYAML(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.CallTool(t.Context(), "get_example_data", nil)
	if err != nil {
		t.Fatal(err)
	}
	txt, ok := res.Content[0].(*mcp.TextContent)
	if !ok || txt.Text != "name: Test\nvalue: 123\nstatus: true\n" || res.StructuredContent == nil {
		t.Fatalf("got %+v", res)
	}
}
