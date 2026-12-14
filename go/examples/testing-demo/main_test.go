package main

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

func TestDefaultGreeting(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	got, err := client.CallToolAs[string](t.Context(), c, "greet", greetArgs{Name: "Go"})
	if err != nil || got != "Hello, Go!" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestResource(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	res, err := c.ReadResource(t.Context(), "demo://greeting/Ada")
	if err != nil || res.Contents[0].Text != "Welcome to FastMCP, Ada!" {
		t.Fatalf("got %v, %v", res, err)
	}
}

func TestPrompt(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, newServer())
	prompt, err := c.GetPrompt(t.Context(), "explain", map[string]string{"topic": "channels", "detail_level": "simple"})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := prompt.Messages[0].Content.(*mcp.TextContent)
	if !ok || text.Text != "Explain channels in simple terms for beginners." {
		t.Fatalf("got %v", prompt.Messages)
	}
}

func TestMultiplyAcrossTransports(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, newServer())
			got, err := client.CallToolAs[float64](t.Context(), c, "async_multiply", factors{X: 2.5, Y: 3})
			if err != nil || got != 7.5 {
				t.Fatalf("got %v, %v", got, err)
			}
		})
	}
}
