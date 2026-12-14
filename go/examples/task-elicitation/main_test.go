package main

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestMenu(t *testing.T) {
	t.Parallel()
	s := newServer()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	c := fastmcptest.Connect(t, s, client.WithElicitationHandler(func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"cuisine": "Italian", "vegetarian": true}}, nil
	}))
	got, err := client.CallToolAs[string](t.Context(), c, "plan_dinner", nil)
	if err != nil || got != "Tonight's menu: a lovely vegetarian Italian dinner!" {
		t.Fatalf("got %q, %v", got, err)
	}
}
