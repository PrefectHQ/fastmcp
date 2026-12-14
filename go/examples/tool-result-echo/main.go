// Command tool-result-echo includes timing and character counts in result metadata.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type textArgs struct {
	Text string `json:"text"`
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Echo Server")
	fastmcp.AddTool(s, "echo", func(_ context.Context, in textArgs) (*fastmcp.ToolResult, error) {
		start := time.Now()
		length := utf8.RuneCountInString(in.Text)
		words := len(strings.Fields(in.Text))
		return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("Echoed: " + in.Text)}, StructuredContent: map[string]any{"data": in.Text, "length": length}, Meta: mcp.Meta{"execution_time_ms": float64(time.Since(start)) / float64(time.Millisecond), "character_count": length, "word_count": words}}, nil
	})
	return s
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
