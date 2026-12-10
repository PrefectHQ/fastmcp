package client_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// traceExtension declares itself with settings and stamps its _meta key on
// every request.
type traceExtension struct{}

func (traceExtension) Identifier() string { return "test/trace" }

func (traceExtension) Settings() map[string]any { return map[string]any{"version": 2} }

func (traceExtension) Register(c *mcp.Client) {
	c.AddSendingMiddleware(stamp("test/trace", "traced"))
}

// stamp returns middleware that sets one _meta key on every request that
// has params.
func stamp(key, value string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if params := req.GetParams(); params != nil {
				meta := mcp.Meta{}
				for k, v := range params.GetMeta() {
					meta[k] = v
				}
				meta[key] = value
				params.SetMeta(meta)
			}
			return next(ctx, method, req)
		}
	}
}

// metaTool reports the _meta values of the call it receives, for the given
// keys.
func metaTool(keys ...string) mcp.ToolHandler {
	return func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var parts []string
		for _, key := range keys {
			parts = append(parts, key+"="+asString(req.Params.GetMeta()[key]))
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(parts, " ")}}}, nil
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func TestExtensionIsDeclaredAndRegistered(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("ext")
	addTool(s, "caps", func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		settings, _ := req.ClientCapabilities().Extensions["test/trace"].(map[string]any)
		text := fmt.Sprint(settings["version"]) + "|" + asString(req.Params.GetMeta()["test/trace"])
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	})
	c := connect(t, s, client.WithExtension(traceExtension{}))

	got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)

	if err != nil || got != "2|traced" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// appendMeta returns middleware that appends value to the _meta string at
// key, so the final string shows the order the middleware ran in.
func appendMeta(key, value string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if params := req.GetParams(); params != nil {
				meta := mcp.Meta{}
				for k, v := range params.GetMeta() {
					meta[k] = v
				}
				meta[key] = asString(meta[key]) + value
				params.SetMeta(meta)
			}
			return next(ctx, method, req)
		}
	}
}

func TestMiddlewareGivenEarlierRunsFirst(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("mw")
	addTool(s, "meta", metaTool("order"))
	c := connect(t, s, client.WithMiddleware(appendMeta("order", "1"), appendMeta("order", "2")), client.WithMiddleware(appendMeta("order", "3")))

	got, err := client.CallToolAs[string](t.Context(), c, "meta", nil)

	if err != nil || got != "order=123" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// bareExtension implements only what BaseExtension does not.
type bareExtension struct{ client.BaseExtension }

func (bareExtension) Identifier() string { return "test/bare" }

func TestBaseExtensionDeclaresAnEmptyObject(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("ext")
	addTool(s, "caps", func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprint(req.ClientCapabilities().Extensions["test/bare"])}}}, nil
	})
	c := connect(t, s, client.WithExtension(bareExtension{}))

	got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)

	if err != nil || got != "map[]" {
		t.Fatalf("got %q, %v", got, err)
	}
}
