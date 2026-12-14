package main

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestSurvey(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer(), client.WithElicitationHandler(func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"favorite_color": "red", "lucky_number": 7}}, nil
	}))
	got, err := client.CallToolAs[string](t.Context(), c, "survey", nil)
	if err != nil || got != "Got it — you like red and your lucky number is 7." {
		t.Fatalf("got %q, %v", got, err)
	}
}
