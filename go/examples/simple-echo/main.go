// Command simple-echo returns the text passed to its only tool.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type textArgs struct {
	Text string `json:"text"`
}

func echo(_ context.Context, in textArgs) (string, error) { return in.Text, nil }

func newServer() *fastmcp.Server {
	s := fastmcp.New("Echo Server")
	fastmcp.AddTool(s, "echo", echo, fastmcp.Description("Echo the input text."))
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
