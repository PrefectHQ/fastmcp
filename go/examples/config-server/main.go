// Command config-server accepts -name and -debug flags at startup.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type messageArgs struct {
	Message string `json:"message"`
}

var (
	serverName = flag.String("name", "ConfigurableServer", "Server name")
	debug      = flag.Bool("debug", false, "Show debug details")
)

func newServer() *fastmcp.Server {
	return configured(*serverName, *debug)
}

func configured(name string, debugMode bool) *fastmcp.Server {
	display := name
	if debugMode {
		display += " (Debug)"
	}
	s := fastmcp.New(display)
	fastmcp.AddTool(s, "get_status", func(context.Context, struct{}) (map[string]any, error) {
		return map[string]any{"server_name": display, "debug_mode": debugMode, "original_name": name}, nil
	})
	fastmcp.AddTool(s, "echo_message", func(_ context.Context, in messageArgs) (string, error) {
		if debugMode {
			return "[DEBUG] Echoing: " + in.Message, nil
		}
		return in.Message, nil
	})
	return s
}

func main() {
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newServer().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
