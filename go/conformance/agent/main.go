// Command conformance-agent is the Go side of the cross-language conformance
// suite: serve runs the fixture server, and drive runs FastMCP's client. The
// contract both follow is in conformance/docs/agent.md at the repository root.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: conformance-agent serve [--port PORT] [--auth] | drive")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1], os.Args[2:])
	stop()
	if err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, command string, args []string) error {
	switch command {
	case "serve":
		return serve(ctx, args)
	case "drive":
		return drive(ctx, os.Stdin, os.Stdout)
	}
	return fmt.Errorf("unknown command %q", command)
}

func serve(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	port := flags.Int("port", 0, "serve HTTP here; stdio without it")
	auth := flags.Bool("auth", false, "accept only the bearer token good")
	if err := flags.Parse(args); err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	s := newFixture(*auth, fastmcp.WithLogger(logger))
	if *port == 0 {
		return s.Run(ctx)
	}
	return s.Run(ctx, fastmcp.HTTP(fmt.Sprintf("127.0.0.1:%d", *port)))
}
