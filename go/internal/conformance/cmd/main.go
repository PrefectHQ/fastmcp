// Command conformance serves the conformance server. `make conformance`
// runs it over HTTP and points the MCP conformance suite at it.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/prefectlabs/fastmcp-go/internal/conformance"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := conformance.New().Run(ctx)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
