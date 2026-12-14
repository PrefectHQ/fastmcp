// Command in-memory-proxy forwards calls to a second server in the same process.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type messageArgs struct {
	Message string `json:"message"`
}

func newServer() *fastmcp.Server {
	original := fastmcp.New("OriginalEchoServer")
	fastmcp.AddTool(original, "echo", func(_ context.Context, in messageArgs) (string, error) {
		return "Original server echoes: " + in.Message, nil
	})
	return fastmcp.NewProxy("InMemoryProxy", fastmcp.ProxyTransport(original.InMemory()))
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
