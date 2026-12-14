// Command text-me keeps a local SMS outbox without sending any messages.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type message struct {
	Text string `json:"text_content"`
}

func newServer() *fastmcp.Server {
	s := fastmcp.New("Text me")
	var mu sync.Mutex
	var outbox []string
	fastmcp.AddTool(s, "textme", func(_ context.Context, in message) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		outbox = append(outbox, in.Text)
		return fmt.Sprintf("Queued message %d", len(outbox)), nil
	}, fastmcp.Description("Queue a message locally without sending an SMS."))
	fastmcp.AddTool(s, "outbox", func(context.Context, struct{}) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(outbox, "\n"), nil
	}, fastmcp.ReadOnly())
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
