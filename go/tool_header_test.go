package fastmcp_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type regionArgs struct {
	Region string `json:"region" jsonschema:"Where to look" mcpheader:"Region"`
}

// callWithHeaders posts a tools/call for deploy and returns the status and
// body of the response.
func callWithHeaders(t *testing.T, url string, extra http.Header) (int, string) {
	t.Helper()
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},"name":"deploy","arguments":{"region":"us-west1"}}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "deploy")
	for k, v := range extra {
		req.Header[k] = v
	}
	resp, err := ownClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(got)
}

func TestMCPHeaderTagMakesTheServerCheckTheParamHeader(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("web", withTestStateKey())
	fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil })
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct {
		header http.Header
		want   int
	}{
		"matching header":  {http.Header{"Mcp-Param-Region": {"us-west1"}}, http.StatusOK},
		"missing header":   {nil, http.StatusBadRequest},
		"mismatched value": {http.Header{"Mcp-Param-Region": {"eu-west1"}}, http.StatusBadRequest},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, body := callWithHeaders(t, web.URL, c.header)

			if got != c.want {
				t.Fatalf("status %d, want %d: %s", got, c.want, body)
			}
		})
	}
}

// headerChecker is middleware that refuses a tools/call whose headers
// CheckToolCallHeaders refuses, before the layers after it run.
type headerChecker struct{ fastmcp.BaseMiddleware }

func (headerChecker) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if err := fastmcp.CheckToolCallHeaders(ctx); err != nil {
		return nil, err
	}
	return next(ctx, req)
}

func TestCheckToolCallHeadersSkipsAToolThatAuthMiddlewareDenies(t *testing.T) {
	t.Parallel()
	answers := map[string]string{}
	for name, region := range map[string]string{"mismatched": "eu-west1", "matching": "us-west1"} {
		s := fastmcp.New("web", withTestStateKey(), fastmcp.WithMiddleware(headerChecker{}, fastmcp.NewAuthMiddleware(fastmcp.RequireScopes("admin"))))
		fastmcp.AddTool(s, "deploy", func(context.Context, regionArgs) (string, error) { return "ok", nil })
		web := httptest.NewServer(s.Handler())
		t.Cleanup(web.Close)
		status, body := callWithHeaders(t, web.URL, http.Header{"Mcp-Param-Region": {region}})
		answers[name] = http.StatusText(status) + " " + body
	}

	if answers["mismatched"] != answers["matching"] || !strings.Contains(answers["mismatched"], "Authorization failed") {
		t.Fatalf("%q", answers)
	}
}
