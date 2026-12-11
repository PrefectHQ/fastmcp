package fastmcp_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// deniesWeather is a check that denies every component of weatherServer.
var deniesWeather = fastmcp.AuthCheckFunc(func(_ context.Context, a fastmcp.AuthContext) (bool, error) {
	switch c := a.Component.(type) {
	case *mcp.Tool:
		return c.Name != "forecast", nil
	case *mcp.Resource:
		return c.URI != "data://cities", nil
	case *mcp.ResourceTemplate:
		return c.URITemplate != "data://cities/{city}", nil
	case *mcp.Prompt:
		return c.Name != "brief", nil
	}
	return true, nil
})

func TestAFrontAuthCheckHidesBackendComponentsOnEveryPath(t *testing.T) {
	t.Parallel()
	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(weatherServer().InMemory()),
		fastmcp.WithMiddleware(fastmcp.NewAuthMiddleware(deniesWeather)))
	cs := connect(t, proxy)
	ctx := t.Context()
	if got := listedNames(t, proxy); !reflect.DeepEqual(got, make([][]string, 4)) {
		t.Fatalf("listed %v", got)
	}
	call, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "forecast", Arguments: map[string]any{"city": "Oslo"}})
	if err != nil || !call.IsError {
		t.Fatalf("call got %v, %v", call, err)
	}
	_, fixedErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://cities"})
	_, templatedErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://cities/Rome"})
	_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "brief", Arguments: map[string]string{"city": "Kyiv"}})
	for _, err := range []error{fixedErr, templatedErr, promptErr} {
		if err == nil || !strings.Contains(err.Error(), "not found or not authorized") {
			t.Fatalf("got %v", err)
		}
	}
}
