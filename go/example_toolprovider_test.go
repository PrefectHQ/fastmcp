package fastmcp_test

import (
	"context"
	"fmt"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// weather is a provider that serves the tool "forecast".
type weather struct{ fastmcp.BaseProvider }

func (weather) ListTools(context.Context) ([]*mcp.Tool, error) {
	return []*mcp.Tool{{Name: "forecast", InputSchema: map[string]any{"type": "object"}}}, nil
}

func (weather) CallTool(_ context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	if req.Params.Name != "forecast" {
		return nil, false, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "sunny"}}}, true, nil
}

// whoServes is a middleware that prints which provider serves each tool
// it is called for, and the provider's own name for the tool.
type whoServes struct{ fastmcp.BaseMiddleware }

func (whoServes) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	p, tool, ok := fastmcp.ToolProvider(ctx, req.Params.Name)
	_, isWeather := p.(weather)
	fmt.Println(req.Params.Name, "is", tool, "from weather:", ok && isWeather)
	return next(ctx, req)
}

func ExampleToolProvider() {
	s := fastmcp.New("demo")
	s.AddProvider(weather{}, fastmcp.WithNamespace("wx"))
	s.AddMiddleware(whoServes{})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "wx_forecast", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	// Output: wx_forecast is forecast from weather: true
}

// counting wraps a provider and counts the calls it passes on. It is a
// ToolOwner, so ToolProvider, and the extensions that ask it, see the
// provider it wraps.
type counting struct {
	fastmcp.BaseProvider
	inner fastmcp.Provider
	calls *int
}

func (c counting) ListTools(ctx context.Context) ([]*mcp.Tool, error) { return c.inner.ListTools(ctx) }

func (c counting) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	*c.calls++
	return c.inner.CallTool(ctx, req)
}

func (c counting) ToolOwner(_ context.Context, name string) (fastmcp.Provider, string) {
	return c.inner, name
}

func ExampleToolOwner() {
	s := fastmcp.New("demo")
	calls := 0
	s.AddProvider(counting{inner: weather{}, calls: &calls})
	s.AddMiddleware(whoServes{})

	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "forecast", nil); err != nil {
		log.Fatal(err)
	}
	_ = c.Close()
	fmt.Println("calls:", calls)
	// Output:
	// forecast is forecast from weather: true
	// calls: 1
}

func ExampleCheckToolCallHeaders() {
	// Outside a tools/call there are no headers to check.
	fmt.Println(fastmcp.CheckToolCallHeaders(context.Background()))
	// Output: <nil>
}
