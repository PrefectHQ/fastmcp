package fastmcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// recoverToResult answers a failed tool call with a result of its own, as
// a fallback middleware does.
type recoverToResult struct{ fastmcp.BaseMiddleware }

func (recoverToResult) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	if err == nil {
		return res, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fallback"}}}, nil
}

// progressAfter reports progress once a tool call has failed.
type progressAfter struct{ fastmcp.BaseMiddleware }

func (progressAfter) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	fastmcp.Progress(ctx, 1, 1, "failed")
	return res, err
}

// progressBefore reports progress before a tool call runs.
type progressBefore struct{ fastmcp.BaseMiddleware }

func (progressBefore) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	fastmcp.Progress(ctx, 0, 1, "starting")
	return next(ctx, req)
}

// mountedDeploy serves a server with middleware and opts that mounts a child whose
// tool deploy takes a region in an Mcp-Param-Region header.
func mountedDeploy(t *testing.T, middleware fastmcp.Middleware, opts ...fastmcp.ServerOption) string {
	t.Helper()
	child := fastmcp.New("child")
	fastmcp.AddTool(child, "deploy", func(context.Context, regionArgs) (string, error) { return "deployed", nil })
	main := fastmcp.New("web", append([]fastmcp.ServerOption{withTestStateKey(), fastmcp.WithMiddleware(middleware)}, opts...)...)
	main.Mount(child)
	web := httptest.NewServer(main.Handler())
	t.Cleanup(web.Close)
	return web.URL
}

// mismatchedCall is a call of deploy with a progress token, which goes with
// a mismatched Mcp-Param-Region header.
const mismatchedCall = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"_meta":{"progressToken":"p","io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"deploy","arguments":{"region":"us-west1"}}}`

func TestTheRefusalsStatusGoesOnlyWithTheRefusalsOwnResponse(t *testing.T) {
	t.Parallel()
	traced := fastmcp.WithTelemetry(signaledTelemetry{seen: make(chan string, 8)})
	cases := map[string]struct {
		middleware  fastmcp.Middleware
		opts        []fastmcp.ServerOption
		status      int
		contentType string
		body        []string
	}{
		"refusal":            {fastmcp.BaseMiddleware{}, nil, http.StatusBadRequest, "application/json", []string{`{"jsonrpc":"2.0","id":7,"error":{"code":-32020,`}},
		"traced refusal":     {fastmcp.BaseMiddleware{}, []fastmcp.ServerOption{traced}, http.StatusBadRequest, "application/json", []string{`{"jsonrpc":"2.0","id":7,"error":{"code":-32020,`}},
		"fallback result":    {recoverToResult{}, nil, http.StatusOK, "text/event-stream", []string{`"text":"fallback"`}},
		"progress after it":  {progressAfter{}, nil, http.StatusOK, "text/event-stream", []string{`notifications/progress`, `"code":-32020`}},
		"progress before it": {progressBefore{}, nil, http.StatusOK, "text/event-stream", []string{`notifications/progress`, `"code":-32020`}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := mountedDeploy(t, c.middleware, c.opts...)

			got := postBody(t, url, mismatchedCall, http.Header{
				"Mcp-Method": {"tools/call"}, "Mcp-Name": {"deploy"}, "Mcp-Param-Region": {"eu-west1"},
			})

			if got.StatusCode != c.status || !strings.HasPrefix(got.Header.Get("Content-Type"), c.contentType) {
				t.Fatalf("got %d %q: %s", got.StatusCode, got.Header.Get("Content-Type"), got.body)
			}
			for _, part := range c.body {
				if !strings.Contains(got.body, part) {
					t.Fatalf("the body lacks %s: %s", part, got.body)
				}
			}
		})
	}
}
