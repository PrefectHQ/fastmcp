// Command echo echoes input through tools, resources and prompts.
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
	fastmcp.AddTool(s, "echo_tool", echo)
	fastmcp.AddResource(s, "echo://static", func(context.Context) (string, error) { return "Echo!", nil })
	fastmcp.AddResourceTemplate(s, "echo://{text}", func(_ context.Context, in textArgs) (string, error) { return "Echo: " + in.Text, nil })
	fastmcp.AddPrompt(s, "echo", echo)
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
