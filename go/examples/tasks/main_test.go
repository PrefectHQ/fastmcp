package main

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestConcurrentTasks(t *testing.T) {
	t.Parallel()
	s := newServer()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	c := fastmcptest.Connect(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, err := c.CallToolTask(ctx, "slow_computation", work{Label: "A", Duration: 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := client.CallToolAs[string](ctx, c, "slow_computation", work{Label: "B", Duration: 1})
	if err != nil || b != "B finished in 1s" {
		t.Fatalf("got %q, %v", b, err)
	}
	res, err := a.Result(ctx)
	if err != nil {
		t.Fatal(err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || text.Text != "A finished in 1s" {
		t.Fatalf("got %v", res.Content)
	}
}
