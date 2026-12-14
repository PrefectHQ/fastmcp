package fastmcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// privateFiles lists the same skill for everyone but restricts its files.
type privateFiles struct {
	fastmcp.BaseMiddleware
	header string
	values []string
}

func (m privateFiles) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "resources/read" && !slices.Equal(fastmcp.AllHeaders(ctx).Values(m.header), m.values) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "unknown resource"}
	}
	return next(ctx, method, req)
}

func skillHTTP(handler http.Handler, headers http.Header) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		for name, values := range headers {
			req.Header[name] = values
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result(), nil
	})}
}

func skillCount(t *testing.T, front http.Handler, headers http.Header) int {
	t.Helper()
	c, err := client.Connect(t.Context(), client.HTTP("http://localhost/mcp", client.WithHTTPClient(skillHTTP(front, headers))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	entries, err := c.ListSkills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestAProxyChecksSkillFilesForEachCaller(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ttl             time.Duration
		header          string
		allowed, denied []string
	}{
		"cached list":           {time.Hour, "Authorization", []string{"Bearer alice"}, []string{"Bearer bob"}},
		"same entry on refresh": {0, "Authorization", []string{"Bearer alice"}, nil},
		"second tenant value":   {time.Hour, "X-Tenant", []string{"app", "alice"}, []string{"app", "bob"}},
		"raw header bytes":      {time.Hour, "X-Tenant", []string{"\xff"}, []string{"\xfe"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backend := fastmcp.New("backend", fastmcp.WithMiddleware(privateFiles{header: tc.header, values: tc.allowed}))
			backend.AddSkill(deploySkill())
			target := fastmcp.ProxyURL("http://localhost/mcp", fastmcp.WithBackendHTTPClient(skillHTTP(backend.Handler(), nil)))
			proxy := fastmcp.New("front")
			proxy.AddSkillsProvider(fastmcp.NewProxyProvider(target, fastmcp.WithProxySkills(), fastmcp.WithProxyCacheTTL(tc.ttl)))
			front := proxy.Handler()
			if got := skillCount(t, front, http.Header{tc.header: tc.allowed}); got != 1 {
				t.Fatalf("allowed caller saw %d skills", got)
			}
			if got := skillCount(t, front, http.Header{tc.header: tc.denied}); got != 0 {
				t.Fatalf("denied caller saw %d skills", got)
			}
		})
	}
}

type cancelSkillRead struct {
	fastmcp.BaseMiddleware
	cancel context.CancelFunc
}

func (m cancelSkillRead) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	if method == "resources/read" {
		m.cancel()
	}
	return next(ctx, method, req)
}

func TestAProxyDoesNotCacheAPartialCatalogAfterCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backend := fastmcp.New("backend", fastmcp.WithMiddleware(cancelSkillRead{cancel: cancel}))
	backend.AddSkill(deploySkill())
	proxy := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithProxySkills())
	if _, err := proxy.Skills(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled read returned %v", err)
	}
	catalog, err := proxy.Skills(t.Context())
	if err != nil || catalog["deploy"] == nil {
		t.Fatalf("retry returned %v, %v", catalog, err)
	}
}
