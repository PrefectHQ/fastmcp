package main

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestEcho(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[string](t.Context(), c, "echo_tool", textArgs{Text: "hello"})
	if err != nil || got != "hello" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestEchoResource(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.ReadResource(t.Context(), "echo://hello")
	if err != nil || res.Contents[0].Text != "Echo: hello" {
		t.Fatalf("got %v, %v", res, err)
	}
}

func TestEchoPrompt(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	prompt, err := c.GetPrompt(t.Context(), "echo", map[string]string{"text": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := prompt.Messages[0].Content.(*mcp.TextContent)
	if !ok || text.Text != "hello" {
		t.Fatalf("got %v", prompt.Messages)
	}
}
