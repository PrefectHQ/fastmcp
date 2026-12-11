package transform_test

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// call calls the tool name and returns the text of its first block, with
// "error: " in front when the result is a tool error, or the protocol
// error's text.
func call(t *testing.T, c *client.Client, name string, args any) string {
	t.Helper()
	res, err := c.CallToolRaw(t.Context(), name, args)
	if err != nil {
		return "protocol: " + err.Error()
	}
	text := ""
	if len(res.Content) > 0 {
		block, _ := res.Content[0].(*mcp.TextContent)
		text = block.Text
	}
	if res.IsError {
		return "error: " + text
	}
	return text
}

// toolNames lists the tools c sees.
func toolNames(t *testing.T, c *client.Client) []string {
	t.Helper()
	tools, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(tools))
	for i, tool := range tools {
		out[i] = tool.Name
	}
	return out
}

// serve connects a client to s with ts added.
func serve(t *testing.T, s *fastmcp.Server, ts ...fastmcp.Transform) *client.Client {
	t.Helper()
	for _, tr := range ts {
		s.AddTransform(tr)
	}
	return fastmcptest.Connect(t, s)
}

// refusing is middleware that refuses one method.
type refusing struct {
	fastmcp.BaseMiddleware
	method string
}

func (m refusing) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == m.method {
		return nil, errors.New("refused " + method)
	}
	return next(ctx, method, req)
}
