package fastmcp_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// fragileBackend answers with JSON-RPC errors where a server's own
// components would not: tool "rpc" with -32000, reads of data://coded
// with -32099, reads of data://empty with no contents, and prompts/list
// with method not found. Its prompt
// "secret" fails, which its boundary sends as a JSON-RPC error, and its
// template data://items/{id} finds nothing.
type fragileBackend struct{ fastmcp.BaseMiddleware }

func (fragileBackend) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if req.Params.Name == "rpc" {
		return nil, &jsonrpc.Error{Code: -32000, Message: "backend secret"}
	}
	return next(ctx, req)
}

func (fragileBackend) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	switch req.Params.URI {
	case "data://empty":
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{}}, nil
	case "data://coded":
		return nil, &jsonrpc.Error{Code: -32099, Message: "custom read code"}
	}
	return next(ctx, req)
}

func (fragileBackend) OnListPrompts(context.Context, *mcp.ListPromptsRequest, fastmcp.CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Method not found"}
}

func fragileServer() *fastmcp.Server {
	s := fastmcp.New("fragile", fastmcp.WithMiddleware(fragileBackend{}))
	fastmcp.AddTool(s, "rpc", func(context.Context, proxyNone) (string, error) { return "unreached", nil })
	fastmcp.AddTool(s, "boom", func(context.Context, proxyNone) (string, error) { return "", errors.New("tool failed") })
	fastmcp.AddResource(s, "data://empty", returns("unreached", nil))
	fastmcp.AddResource(s, "data://coded", returns("unreached", nil))
	fastmcp.AddResourceTemplate(s, "data://items/{id}", func(context.Context, struct {
		ID string `json:"id"`
	},
	) (string, error) {
		return "", fastmcp.ErrNotFound
	})
	return s
}

// proxyOutcome returns what a client of a proxy to backend, built with
// opts, sees for one request: a tool error's text, or a JSON-RPC error's
// message.
func proxyOutcome(t *testing.T, backend *fastmcp.Server, request func(context.Context, *mcp.ClientSession) error, opts ...fastmcp.ServerOption) string {
	t.Helper()
	cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(backend.InMemory()), opts...))
	err := request(t.Context(), cs)
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return rpcErr.Message
	}
	if err != nil {
		t.Fatal(err)
	}
	return ""
}

func proxyCall(name string, out *string) func(context.Context, *mcp.ClientSession) error {
	return func(ctx context.Context, cs *mcp.ClientSession) error {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name})
		if err == nil && res.IsError {
			text, _ := res.Content[0].(*mcp.TextContent)
			*out = text.Text
		}
		return err
	}
}

func TestAProxyMasksBackendErrorsAsTheFrontServerSays(t *testing.T) {
	t.Parallel()
	read := func(uri string) func(context.Context, *mcp.ClientSession) error {
		return func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
			return err
		}
	}
	getPrompt := func(ctx context.Context, cs *mcp.ClientSession) error {
		_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "secret"})
		return err
	}
	cases := map[string]struct {
		backend *fastmcp.Server
		request func(*string) func(context.Context, *mcp.ClientSession) error
		masked  string
		shown   string
	}{
		"a JSON-RPC error from a tool": {
			fragileServer(), func(out *string) func(context.Context, *mcp.ClientSession) error { return proxyCall("rpc", out) },
			"Error calling tool 'rpc'", "backend secret",
		},
		"a tool's own error result": {
			fragileServer(), func(out *string) func(context.Context, *mcp.ClientSession) error { return proxyCall("boom", out) },
			"Error calling tool 'boom': tool failed", "Error calling tool 'boom': tool failed",
		},
		"a read with no contents": {
			fragileServer(), func(*string) func(context.Context, *mcp.ClientSession) error { return read("data://empty") },
			"Error reading resource 'data://empty'", "no contents for data://empty",
		},
		"a resource the backend does not find": {
			fragileServer(), func(*string) func(context.Context, *mcp.ClientSession) error { return read("data://items/7") },
			"Resource not found: 'data://items/7'", "Resource not found: 'data://items/7'",
		},
		"a read the backend fails with a JSON-RPC error": {
			fragileServer(), func(*string) func(context.Context, *mcp.ClientSession) error { return read("data://coded") },
			"custom read code", "custom read code",
		},
		"a prompt the backend fails with a JSON-RPC error": {
			secretPromptServer(), func(*string) func(context.Context, *mcp.ClientSession) error { return getPrompt },
			"the password is hunter2", "hunter2",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var maskedTool, shownTool string
			masked := proxyOutcome(t, tc.backend, tc.request(&maskedTool), fastmcp.WithMaskErrorDetails()) + maskedTool
			shown := proxyOutcome(t, tc.backend, tc.request(&shownTool)) + shownTool
			if masked != tc.masked || !strings.Contains(shown, tc.shown) {
				t.Fatalf("masked %q, shown %q", masked, shown)
			}
		})
	}
}

// codedPrompts fails every prompts/get with -32099.
type codedPrompts struct{ fastmcp.BaseMiddleware }

func (codedPrompts) OnGetPrompt(context.Context, *mcp.GetPromptRequest, fastmcp.CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	return nil, &jsonrpc.Error{Code: -32099, Message: "custom prompt code"}
}

func secretPromptServer(opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("secret", opts...)
	fastmcp.AddPrompt(s, "secret", func(context.Context, proxyNone) (string, error) {
		return "", errors.New("the password is hunter2")
	})
	return s
}

func TestAProxyListsNothingForAMethodTheBackendLacks(t *testing.T) {
	t.Parallel()
	cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(fragileServer().InMemory())))
	res, err := cs.ListPrompts(t.Context(), nil)
	if err != nil || len(res.Prompts) != 0 {
		t.Fatalf("got %v, %v", res, err)
	}
}

func TestAProxyLeavesNamesTheBackendDoesNotServeToTheNextProvider(t *testing.T) {
	t.Parallel()
	cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(weatherServer().InMemory())))
	ctx := t.Context()
	_, toolErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: "missing"})
	_, readErr := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "other://x"})
	_, promptErr := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "missing"})
	got := []string{toolErr.Error(), readErr.Error(), promptErr.Error()}
	for i, want := range []string{`unknown tool "missing"`, "Resource not found", `unknown prompt "missing"`} {
		if !strings.Contains(got[i], want) {
			t.Fatalf("got %q", got)
		}
	}
}

func TestAProxyReportsABackendItCannotReach(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(nil)
	gone.Close()
	cases := map[string]func(*string) func(context.Context, *mcp.ClientSession) error{
		"a call": func(out *string) func(context.Context, *mcp.ClientSession) error { return proxyCall("forecast", out) },
		"a read": func(*string) func(context.Context, *mcp.ClientSession) error {
			return func(ctx context.Context, cs *mcp.ClientSession) error {
				_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://cities"})
				return err
			}
		},
		"a prompt": func(*string) func(context.Context, *mcp.ClientSession) error {
			return func(ctx context.Context, cs *mcp.ClientSession) error {
				_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "brief"})
				return err
			}
		},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var tool string
			cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyURL(gone.URL)))
			err := request(&tool)(t.Context(), cs)
			got := tool
			if err != nil {
				got = err.Error()
			}
			if !strings.Contains(got, "connecting to the proxy's backend") {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestAProxyListsNothingFromABackendItCannotReach(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(nil)
	gone.Close()
	c := fastmcptest.Connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyURL(gone.URL)))
	tools, err := c.ListTools(t.Context())
	if err != nil || len(tools) != 0 {
		t.Fatalf("got %v, %v", tools, err)
	}
}

func TestAProxyPassesABackendsErrorCodeOnReadsAndPrompts(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		backend *fastmcp.Server
		request func(context.Context, *mcp.ClientSession) error
		code    int64
	}{
		"a read": {fragileServer(), func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "data://coded"})
			return err
		}, -32099},
		"a prompt": {secretPromptServer(fastmcp.WithMiddleware(codedPrompts{})), func(ctx context.Context, cs *mcp.ClientSession) error {
			_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "secret"})
			return err
		}, -32099},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(tc.backend.InMemory()), fastmcp.WithMaskErrorDetails()))
			rpcErr, ok := errors.AsType[*jsonrpc.Error](tc.request(t.Context(), cs))
			if !ok || rpcErr.Code != tc.code {
				t.Fatalf("got %v", rpcErr)
			}
		})
	}
}

// failingBackendLists fails tools/list and resources/list.
type failingBackendLists struct{ fastmcp.BaseMiddleware }

func (failingBackendLists) OnListTools(context.Context, *mcp.ListToolsRequest, fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "no tools today"}
}

func (failingBackendLists) OnListResources(context.Context, *mcp.ListResourcesRequest, fastmcp.CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "no resources today"}
}

func TestAProxyReportsAListTheBackendFails(t *testing.T) {
	t.Parallel()
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(fastmcp.New("failing", fastmcp.WithMiddleware(failingBackendLists{})).InMemory()))
	_, toolsErr := p.ListTools(t.Context())
	_, resourcesErr := p.ListResources(t.Context())
	if toolsErr == nil || resourcesErr == nil {
		t.Fatalf("got %v and %v", toolsErr, resourcesErr)
	}
}
