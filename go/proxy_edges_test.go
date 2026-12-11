package fastmcp_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestAProxyRefusesABackendThatNegotiatesAnotherVersion(t *testing.T) {
	t.Parallel()
	old := mcp.NewServer(&mcp.Implementation{Name: "old"}, nil)
	old.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "server/discover" {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Method not found"}
			}
			return next(ctx, method, req)
		}
	})
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := old.Connect(t.Context(), serverEnd, nil); err != nil {
		t.Fatal(err)
	}
	_, err := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(clientEnd)).ListTools(t.Context())
	if err == nil || !strings.Contains(err.Error(), "negotiated protocol version") {
		t.Fatalf("got %v", err)
	}
}

func TestACommandProxyReportsAProgramThatDoesNotStart(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewProxyProvider(fastmcp.ProxyCommand(t.TempDir()+"/missing", nil))
	if _, err := p.ListTools(t.Context()); err == nil {
		t.Fatal("no error")
	}
	if err := p.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAProxyProviderServesACallOutsideARequest(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(weatherServer().InMemory()))
	res, served, err := p.CallTool(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "forecast"}})
	if err != nil || !served {
		t.Fatalf("got %v, %v", served, err)
	}
	// The backend refuses the call without its argument.
	if result, ok := res.(*mcp.CallToolResult); !ok || !result.IsError {
		t.Fatalf("got %v", res)
	}
}

func TestAProxyUsesTheBackendHTTPClient(t *testing.T) {
	t.Parallel()
	var used bool
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(req)
	})}
	p := fastmcp.NewProxyProvider(fastmcp.ProxyURL(backendURL(t, weatherServer()), fastmcp.WithBackendHTTPClient(client)))
	if _, err := p.ListTools(t.Context()); err != nil || !used {
		t.Fatalf("got %v, %v", used, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// oddTemplates lists a template the proxy cannot parse, and fails to list
// templates for a caller that sets the header X-Fail.
type oddTemplates struct{ fastmcp.BaseMiddleware }

func (oddTemplates) OnListResourceTemplates(ctx context.Context, _ *mcp.ListResourceTemplatesRequest, _ fastmcp.CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error) {
	if fastmcp.AllHeaders(ctx).Get("X-Fail") != "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "no templates today"}
	}
	return &mcp.ListResourceTemplatesResult{ResourceTemplates: []*mcp.ResourceTemplate{{Name: "odd", URITemplate: "odd://{+path}"}}}, nil
}

func TestAProxyReadsThroughATemplateItCannotParse(t *testing.T) {
	t.Parallel()
	backend := fastmcp.New("odd", fastmcp.WithMiddleware(oddTemplates{}))
	cases := map[string]struct {
		target fastmcp.ProxyTarget
		want   string
	}{
		"which matches every URI": {fastmcp.ProxyURL(backendURL(t, backend)), "Resource not found"},
		"when the templates fail": {fastmcp.ProxyURL(backendURL(t, backend), fastmcp.WithBackendHeader("X-Fail", "1")), "no templates today"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, fastmcp.NewProxy("proxy", tc.target))
			_, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "odd://a/b"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
