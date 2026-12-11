package middleware_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/middleware"
	"github.com/prefectlabs/fastmcp-go/store"
	"github.com/prefectlabs/fastmcp-go/transform"
)

func TestAddingMiddlewareInvalidatesCachedCalls(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	first := f.callCount(t, 1)
	f.server.AddMiddleware(fastmcp.BaseMiddleware{})
	if next := f.callCount(t, 1); first == next {
		t.Fatalf("both middleware chains returned %q", next)
	}
}

func TestResourceUpdateInvalidatesCachedReads(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	ctx := t.Context()
	first, err := f.client.ReadResource(ctx, "data://count")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.server.NotifyResourceUpdated(ctx, "data://count"); err != nil {
		t.Fatal(err)
	}
	second, err := f.client.ReadResource(ctx, "data://count")
	if err != nil || first.Contents[0].Text == second.Contents[0].Text {
		t.Fatalf("reread returned %v, %v", second, err)
	}
}

// handlerTransport sends the client's real HTTP requests through a handler
// in process, so it can share a server with the stdio transport in this test.
type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestTokenlessResponsesBelongToTheirTransport(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	fastmcp.AddTool(f.server, "transport", func(ctx context.Context, _ struct{}) (string, error) {
		return fastmcp.Transport(ctx), nil
	})
	for _, tr := range fastmcptest.Transports()[:2] {
		result, err := tr.Connect(t, f.server).CallTool(t.Context(), "transport", nil)
		if err != nil || firstText(result) != tr.Name {
			t.Fatalf("%s returned %v, %v", tr.Name, result, err)
		}
	}
	transport := handlerTransport{f.server.Handler()}
	httpClient, err := client.Connect(t.Context(), client.HTTP("http://localhost/mcp", client.WithHTTPClient(&http.Client{Transport: transport})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = httpClient.Close() })
	result, err := httpClient.CallTool(t.Context(), "transport", nil)
	if err != nil || firstText(result) != "streamable-http" {
		t.Fatalf("HTTP returned %v, %v", result, err)
	}
}

func TestListsFollowRulesWrittenByAnotherServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		sessions := store.NewMemory()
		cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{
			ListTools: middleware.CacheSettings{TTL: 48 * time.Hour},
		})
		s := fastmcp.New("reader", fastmcp.WithSessionStore(sessions), fastmcp.WithMiddleware(cache))
		fastmcp.AddTool(s, "square", func(context.Context, struct{}) (int, error) { return 4, nil })
		reader := fastmcptest.Connect(t, s)
		writer := fastmcp.New("writer", fastmcp.WithSessionStore(sessions))
		fastmcp.AddTool(writer, "hide", func(ctx context.Context, _ struct{}) (string, error) {
			return "", fastmcp.DisableComponents(ctx, fastmcp.Match{Names: []string{"square"}})
		})
		initial, err := reader.ListTools(ctx)
		if err != nil || len(initial) != 1 {
			t.Fatalf("initial tools %v, %v", initial, err)
		}
		_, err = fastmcptest.Connect(t, writer).CallTool(ctx, "hide", nil)
		if err != nil {
			t.Fatal(err)
		}
		hidden, err := reader.ListTools(ctx)
		if err != nil || len(hidden) != 0 {
			t.Fatalf("tools after rule change %v, %v", hidden, err)
		}
		time.Sleep(24 * time.Hour)
		expired, err := reader.ListTools(ctx)
		if err != nil || len(expired) != 1 {
			t.Fatalf("tools after rule expiry %v, %v", expired, err)
		}
	})
}

func TestSDKRegistryChangesAreVisibleAfterAList(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	sdk := f.server.MCP()
	sdk.AddTool(&mcp.Tool{Name: "sdk", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	before, err := f.client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sdk.RemoveTools("sdk")
	after, err := f.client.ListTools(t.Context())
	if err != nil || len(after) != len(before)-1 {
		t.Fatalf("tool counts before %d and after %d, %v", len(before), len(after), err)
	}
}

type warmingProvider struct {
	fastmcp.BaseProvider
	ready atomic.Bool
}

func (p *warmingProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	if !p.ready.Load() {
		return nil, errors.New("starting")
	}
	return []*mcp.Tool{{Name: "ready", InputSchema: map[string]any{"type": "object"}}}, nil
}

func TestAProviderCanRecoverAfterAPartialList(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	p := &warmingProvider{}
	f.server.AddProvider(p)
	if _, err := f.client.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.ready.Store(true)
	after, err := f.client.ListTools(t.Context())
	if err != nil || !slices.Contains(toolNames(after), "ready") {
		t.Fatalf("tools after recovery %v, %v", toolNames(after), err)
	}
}

func TestFreshServersStartWithTheirOwnCache(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	for _, name := range []string{"first", "second"} {
		s := fastmcp.New("service", fastmcp.WithMiddleware(middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{Store: st})))
		fastmcp.AddTool(s, "value", func(context.Context, struct{}) (string, error) { return name, nil })
		res, err := fastmcptest.Connect(t, s).CallTool(t.Context(), "value", nil)
		if err != nil || firstText(res) != name {
			t.Fatalf("server %s returned %v, %v", name, res, err)
		}
	}
}

func TestCachedCallsAndListsRespectCurrentAuthorization(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	var allowed atomic.Bool
	allowed.Store(true)
	fastmcp.AddTool(f.server, "guarded", func(context.Context, struct{}) (string, error) { return "ok", nil }, fastmcp.Authorize(fastmcp.AuthCheckFunc(func(context.Context, fastmcp.AuthContext) (bool, error) { return allowed.Load(), nil })))
	fastmcp.AddTool(f.server, "through", func(ctx context.Context, _ struct{}) (string, error) {
		_, err := fastmcp.CallTool(ctx, "guarded", nil)
		return "ok", err
	})
	ctx := t.Context()
	for _, name := range []string{"guarded", "through"} {
		res, err := f.client.CallTool(ctx, name, nil)
		if err != nil || firstText(res) != "ok" {
			t.Fatalf("%s initially returned %v, %v", name, res, err)
		}
	}
	before, err := f.client.ListTools(ctx)
	if err != nil || !slices.Contains(toolNames(before), "guarded") {
		t.Fatalf("initial list %v, %v", toolNames(before), err)
	}
	allowed.Store(false)
	for _, name := range []string{"guarded", "through"} {
		res, callErr := f.client.CallTool(ctx, name, nil)
		if callErr == nil && !res.IsError {
			t.Errorf("%s still allowed", name)
		}
	}
	after, err := f.client.ListTools(ctx)
	if err != nil || slices.Contains(toolNames(after), "guarded") {
		t.Fatalf("after revocation %v, %v", toolNames(after), err)
	}
}

func TestMountedSkillResourcesStayLive(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	parent := fastmcp.New("parent", fastmcp.WithMiddleware(middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})))
	parent.Mount(f.server, fastmcp.WithNamespace("docs"))
	c := fastmcptest.Connect(t, parent)
	for range 2 {
		if _, err := c.ReadResource(t.Context(), "skill://docs/demo/SKILL.md"); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.runs.Load(); got != 2 {
		t.Fatalf("skill read %d times", got)
	}
}

func TestCachedResultsFollowVerifiedTokenClaims(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]any{"JSON claims": {"source": "test"}, "unencodable claims": {"source": make(chan int)}}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{}}
			s := fastmcp.New("scopes", fastmcp.WithAuth(verifier), fastmcp.WithMiddleware(middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})))
			fastmcp.AddTool(s, "scopes", func(ctx context.Context, _ struct{}) (string, error) {
				token, _ := fastmcp.AccessToken(ctx)
				return strings.Join(token.Scopes, " "), nil
			})
			verifier.Tokens["credential"] = auth.StaticToken{ClientID: "client", Claims: claims, Scopes: []string{"read", "write"}}
			c, err := client.Connect(t.Context(), client.HTTP("http://localhost/mcp", client.WithBearerToken("credential"), client.WithHTTPClient(&http.Client{Transport: handlerTransport{s.Handler()}})))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			first, err := c.CallTool(t.Context(), "scopes", nil)
			if err != nil || firstText(first) != "read write" {
				t.Fatalf("initial scopes %v, %v", first, err)
			}
			verifier.Tokens["credential"] = auth.StaticToken{ClientID: "client", Claims: claims, Scopes: []string{"read"}}
			second, err := c.CallTool(t.Context(), "scopes", nil)
			if err != nil || firstText(second) != "read" {
				t.Fatalf("current scopes %v, %v", second, err)
			}
		})
	}
}

func TestSkillsReadThroughResourcesAsToolsStayLive(t *testing.T) {
	t.Parallel()
	f := newCachedFixture(t, middleware.ResponseCachingOptions{})
	f.server.AddTransform(transform.ResourcesAsTools())
	for range 2 {
		if _, err := f.client.CallTool(t.Context(), "read_resource", map[string]any{"uri": "skill://demo/SKILL.md"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.runs.Load(); got != 2 {
		t.Fatalf("skill read %d times, want 2", got)
	}
}

func TestCachedProxyListsFollowBackendChanges(t *testing.T) {
	t.Parallel()
	backend := fastmcp.New("backend")
	add := func(name string) {
		fastmcp.AddTool(backend, name, func(context.Context, struct{}) (string, error) { return name, nil })
	}
	add("first")
	proxy := fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithMiddleware(middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})))
	c := fastmcptest.Connect(t, proxy)
	first, err := c.ListTools(t.Context())
	if err != nil || len(first) != 1 {
		t.Fatalf("initial tools %v, %v", toolNames(first), err)
	}
	add("second")
	second, err := c.ListTools(t.Context())
	if err != nil || !slices.Contains(toolNames(second), "second") {
		t.Fatalf("after registration %v, %v", toolNames(second), err)
	}
}

func TestProxyCallsUseTheIdentityVerifiedByTheBackend(t *testing.T) {
	t.Parallel()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"first": {ClientID: "first"}, "second": {ClientID: "second"},
	}}
	backend := fastmcp.New("backend", fastmcp.WithAuth(verifier))
	fastmcp.AddTool(backend, "identity", func(ctx context.Context, _ struct{}) (string, error) {
		token, _ := fastmcp.AccessToken(ctx)
		return token.ClientID, nil
	})
	target := fastmcp.ProxyURL("http://localhost/mcp", fastmcp.WithBackendHTTPClient(&http.Client{Transport: handlerTransport{backend.Handler()}}))
	cache := middleware.NewResponseCachingMiddleware(middleware.ResponseCachingOptions{})
	proxy := fastmcp.NewProxy("front", target, fastmcp.WithMiddleware(cache))
	fastmcp.AddTool(proxy, "nested", func(ctx context.Context, _ struct{}) (string, error) {
		res, err := fastmcp.CallTool(ctx, "identity", nil)
		if err != nil {
			return "", err
		}
		return firstText(res), nil
	})
	front := &http.Client{Transport: handlerTransport{proxy.Handler()}}
	for _, name := range []string{"first", "second"} {
		c, err := client.Connect(t.Context(), client.HTTP("http://localhost/mcp", client.WithHTTPClient(front), client.WithBearerToken(name)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		for _, tool := range []string{"identity", "nested"} {
			res, callErr := c.CallTool(t.Context(), tool, nil)
			if callErr != nil || firstText(res) != name {
				t.Errorf("%s called %s: %v, %v", name, tool, res, callErr)
			}
		}
	}
}
