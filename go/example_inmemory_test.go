package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleInMemoryTransport() {
	ctx := context.Background()
	transport := newBookingServer().InMemory()

	c, err := client.Connect(ctx, transport)
	if err != nil {
		log.Fatal(err)
	}
	booked, err := client.CallToolAs[string](ctx, c, "book_room", map[string]any{"room": "Lovelace", "hours": 2})
	fmt.Println(booked, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: booked Lovelace for 2 hours <nil>
}

func ExampleInMemoryTransport_Connect() {
	ctx := context.Background()
	// go-sdk's client connects with the transport as well.
	sdk := mcp.NewClient(&mcp.Implementation{Name: "sdk-client", Version: "1"}, nil)
	session, err := sdk.Connect(ctx, newBookingServer().InMemory(), nil)
	if err != nil {
		log.Fatal(err)
	}
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Tools[0].Name)
	if err := session.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: book_room
}
