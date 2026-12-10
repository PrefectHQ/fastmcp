package client_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func ExampleConnect() {
	s := fastmcp.New("greeter")
	s.MCP().AddTool(&mcp.Tool{Name: "greet", InputSchema: &jsonschema.Schema{Type: "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Hello!"}}}, nil
		})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}

	greeting, err := client.CallToolAs[string](ctx, c, "greet", nil)
	fmt.Println(c.ProtocolVersion(), greeting, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 2026-07-28 Hello! <nil>
}

func ExampleClient() {
	s := fastmcp.New("notes", fastmcp.WithVersion("1.2.0"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name, c.ServerInfo().Version, c.ProtocolVersion())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes 1.2.0 2026-07-28
}

func ExampleHTTP() {
	s := fastmcp.New("notes")
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler())
	web := httptest.NewServer(mux)

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL+"/mcp"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}

func ExampleWithHTTPClient() {
	web := httptest.NewTLSServer(fastmcp.New("notes").Handler())

	// The test server's client trusts the test server's certificate.
	target := client.HTTP(web.URL, client.WithHTTPClient(web.Client()))

	ctx := context.Background()
	c, err := client.Connect(ctx, target)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}

func ExampleHTTPOption() {
	// An HTTPOption is what each of the HTTP options returns. WithTransport
	// makes one that can set any field of the SDK's transport.
	noRetries := client.WithTransport(func(t *mcp.StreamableClientTransport) { t.MaxRetries = -1 })

	web := httptest.NewServer(fastmcp.New("notes").Handler())

	ctx := context.Background()
	c, err := client.Connect(ctx, client.HTTP(web.URL, noRetries))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	web.Close()
	// Output: notes
}

// This example is compiled but not run, because it starts another program.
// The program is a server that calls Run, which serves stdio.
func ExampleCommand() {
	ctx := context.Background()
	c, err := client.Connect(ctx, client.Command("go", "run", "./examples/unit-converter"))
	if err != nil {
		log.Fatal(err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(tools), "tools")
	// Closing the client stops the program.
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
}

func ExampleErrUnsupportedProtocol() {
	// An SDK server that speaks only the protocol version before 2026-07-28.
	old := mcp.NewServer(&mcp.Implementation{Name: "old", Version: "1"},
		&mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	serverEnd, clientEnd := mcp.NewInMemoryTransports()

	ctx := context.Background()
	ss, err := old.Connect(ctx, serverEnd, nil)
	if err != nil {
		log.Fatal(err)
	}

	_, err = client.Connect(ctx, clientEnd)
	fmt.Println(errors.Is(err, client.ErrUnsupportedProtocol))
	fmt.Println(err)
	if err := ss.Close(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// true
	// unsupported MCP protocol version: the server negotiated 2025-11-25, and this client speaks only 2026-07-28
}

func ExampleOption() {
	// An Option is what each of the With options returns.
	// WithClientOptions makes one that can set any field of the SDK's
	// client options.
	withSDKLogger := client.WithClientOptions(func(o *mcp.ClientOptions) {
		o.Logger = slog.New(slog.DiscardHandler)
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory(), withSDKLogger)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes
}

func ExampleClient_Close() {
	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Close())

	_, err = c.ListTools(ctx)
	fmt.Println(err != nil)
	// Output:
	// <nil>
	// true
}

func ExampleClient_ProtocolVersion() {
	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ProtocolVersion())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: 2026-07-28
}

func ExampleClient_ServerInfo() {
	s := fastmcp.New("notes", fastmcp.WithVersion("1.2.0"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	info := c.ServerInfo()
	fmt.Println(info.Name, info.Version)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes 1.2.0
}

func ExampleClient_Session() {
	s := fastmcp.New("notes", fastmcp.WithInstructions("Search before you write."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	// The SDK session has everything the server reported, such as its
	// instructions.
	fmt.Println(c.Session().InitializeResult().Instructions)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: Search before you write.
}

func ExampleClient_Instructions() {
	s := fastmcp.New("notes", fastmcp.WithInstructions("Search before you create."))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Instructions())
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: Search before you create.
}

func ExampleClient_Capabilities() {
	ctx := context.Background()
	c, err := client.Connect(ctx, newCalculator().InMemory())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.Capabilities().Tools != nil)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: true
}
