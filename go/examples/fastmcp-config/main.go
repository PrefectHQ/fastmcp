// Command fastmcp-config exposes its Go runtime settings through a resource.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type (
	textArgs struct {
		Text string `json:"text"`
	}
	numbers struct {
		A int `json:"a"`
		B int `json:"b"`
	}
)

func newServer() *fastmcp.Server {
	s := fastmcp.New("Config Example Server")
	fastmcp.AddTool(s, "add", func(_ context.Context, in numbers) (int, error) { return in.A + in.B, nil })
	fastmcp.AddTool(s, "echo", func(_ context.Context, in textArgs) (string, error) { return "You said: " + in.Text, nil })
	fastmcp.AddResource(s, "config://example", func(context.Context) (string, error) {
		return "Dependencies are pinned in go.mod. Set FASTMCP_TRANSPORT=http to serve Streamable HTTP.", nil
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
