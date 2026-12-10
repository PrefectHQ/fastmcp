package client_test

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"maps"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// auditExtension declares the extension "acme/audit" and tags every request
// with the name of the person acting.
type auditExtension struct{ actor string }

func (auditExtension) Identifier() string { return "acme/audit" }

func (auditExtension) Settings() map[string]any { return map[string]any{"level": "full"} }

func (e auditExtension) Register(c *mcp.Client) {
	c.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if params := req.GetParams(); params != nil {
				// Copy the map, because the caller's params may share it.
				meta := mcp.Meta{"acme/actor": e.actor}
				maps.Copy(meta, params.GetMeta())
				params.SetMeta(meta)
			}
			return next(ctx, method, req)
		}
	})
}

func ExampleExtension() {
	// A tool that reports who the request says is acting.
	s := fastmcp.New("notes")
	s.MCP().AddTool(&mcp.Tool{Name: "whoami", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		actor := fmt.Sprint(req.Params.GetMeta()["acme/actor"])
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: actor}}}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithExtension(auditExtension{actor: "ada"}))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: ada <nil>
}

func ExampleWithExtension() {
	s := fastmcp.New("notes")
	s.MCP().AddTool(&mcp.Tool{Name: "extensions", InputSchema: &jsonschema.Schema{Type: "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		settings := req.ClientCapabilities().Extensions["acme/audit"]
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprint(settings)}}}, nil
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithExtension(auditExtension{actor: "ada"}))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "extensions", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: map[level:full] <nil>
}

func ExampleWithMiddleware() {
	s := fastmcp.New("notes")
	s.MCP().AddTool(&mcp.Tool{Name: "source", InputSchema: &jsonschema.Schema{Type: "object"}}, metaTool("app"))

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithMiddleware(stamp("app", "billing")))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "source", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: app=billing <nil>
}

func ExampleWithCapabilities() {
	s := fastmcp.New("notes")
	s.MCP().AddTool(&mcp.Tool{Name: "caps", InputSchema: &jsonschema.Schema{Type: "object"}}, capabilityTool)

	// Declare the experimental capabilities that no handler option implies.
	caps := &mcp.ClientCapabilities{Experimental: map[string]any{"acme/streaming": map[string]any{}}}

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory(), client.WithCapabilities(caps))
	if err != nil {
		log.Fatal(err)
	}
	got, err := client.CallToolAs[string](ctx, c, "caps", nil)
	fmt.Println(got, err)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: roots=false elicitation=false sampling=false skills=true <nil>
}

func ExampleWithClientOptions() {
	// Send the SDK's own log lines nowhere.
	quiet := client.WithClientOptions(func(o *mcp.ClientOptions) {
		o.Logger = slog.New(slog.DiscardHandler)
	})

	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory(), quiet)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes
}

// minimalExtension names itself and takes the defaults for the rest.
type minimalExtension struct{ client.BaseExtension }

func (minimalExtension) Identifier() string { return "acme/minimal" }

func ExampleBaseExtension() {
	ctx := context.Background()
	c, err := client.Connect(ctx, fastmcp.New("notes").InMemory(), client.WithExtension(minimalExtension{}))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(c.ServerInfo().Name)
	if err := c.Close(); err != nil {
		log.Fatal(err)
	}
	// Output: notes
}

func ExampleBaseExtension_Settings() {
	fmt.Println(client.BaseExtension{}.Settings() == nil)
	// Output: true
}

func ExampleBaseExtension_Register() {
	// Register adds nothing to the SDK client.
	client.BaseExtension{}.Register(mcp.NewClient(&mcp.Implementation{Name: "x", Version: "1"}, nil))
	fmt.Println("ok")
	// Output: ok
}
