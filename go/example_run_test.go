package fastmcp_test

import (
	"context"
	"fmt"
	"log"
	"net"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func ExampleServer_Run() {
	// A program passes a context from signal.NotifyContext, and calls Run
	// with no options to serve stdio, or HTTP when FASTMCP_TRANSPORT=http.
	ctx, stop := context.WithCancel(context.Background())
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- fastmcp.New("notes").Run(ctx, fastmcp.WithListener(ln)) }()

	c := mcp.NewClient(&mcp.Implementation{Name: "example", Version: "0"}, nil)
	cs, err := c.Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: "http://" + ln.Addr().String() + "/mcp"},
		&mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(cs.InitializeResult().ServerInfo.Name)
	_ = cs.Close()

	stop()
	fmt.Println(<-done)
	// Output:
	// notes
	// <nil>
}
