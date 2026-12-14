package main

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestReload(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	before, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.CallTool(t.Context(), "reload", nil); err != nil {
		t.Fatal(err)
	}
	after, err := c.ListTools(t.Context())
	if err != nil || len(after) != len(before)+1 {
		t.Fatalf("got %+v, %v", after, err)
	}
}

func TestReloadedDivision(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	if _, err := c.CallTool(t.Context(), "reload", nil); err != nil {
		t.Fatal(err)
	}
	res, err := c.CallTool(t.Context(), "divide_numbers", map[string]int{"a": 6, "b": 2})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || text.Text != "3" {
		t.Fatalf("got %v", res.Content)
	}
}

func TestMissingOperand(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	if _, err := c.CallTool(t.Context(), "add_numbers", map[string]int{"a": 6}); err == nil {
		t.Fatal("accepted missing b")
	}
}
