package fastmcp_test

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// countsLists counts the tools/list requests a server answers.
type countsLists struct {
	fastmcp.BaseMiddleware
	n *atomic.Int64
}

func (m countsLists) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	m.n.Add(1)
	return next(ctx, req)
}

// backendLists makes a proxy with opts to a weather server, runs steps
// against it, the first with a client of the proxy, and returns how many
// times the backend listed its tools.
func backendLists(t *testing.T, steps func(context.Context, *mcp.ClientSession), opts ...fastmcp.ProxyOption) int64 {
	t.Helper()
	var lists atomic.Int64
	backend := weatherServer(fastmcp.WithMiddleware(countsLists{n: &lists}))
	proxy := fastmcp.New("proxy")
	proxy.AddProvider(fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()), opts...))
	steps(t.Context(), connect(t, proxy))
	return lists.Load()
}

func callForecast(ctx context.Context, cs *mcp.ClientSession) {
	_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "forecast", Arguments: map[string]any{"city": "Oslo"}})
}

func TestAProxyFindsCallsInItsCachedList(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		steps func(context.Context, *mcp.ClientSession)
		opts  []fastmcp.ProxyOption
		want  int64
	}{
		"two calls": {
			steps: func(ctx context.Context, cs *mcp.ClientSession) { callForecast(ctx, cs); callForecast(ctx, cs) },
			want:  1,
		},
		"a list and a call": {
			steps: func(ctx context.Context, cs *mcp.ClientSession) { _, _ = cs.ListTools(ctx, nil); callForecast(ctx, cs) },
			want:  1,
		},
		"two lists": {
			steps: func(ctx context.Context, cs *mcp.ClientSession) {
				_, _ = cs.ListTools(ctx, nil)
				_, _ = cs.ListTools(ctx, nil)
			},
			want: 2,
		},
		"two calls without a cache": {
			steps: func(ctx context.Context, cs *mcp.ClientSession) { callForecast(ctx, cs); callForecast(ctx, cs) },
			opts:  []fastmcp.ProxyOption{fastmcp.WithProxyCacheTTL(0)},
			// Each call lists once to check its arguments and once to
			// find the tool.
			want: 4,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := backendLists(t, tc.steps, tc.opts...); got != tc.want {
				t.Fatalf("the backend listed %d times, want %d", got, tc.want)
			}
		})
	}
}

func TestAProxyListsAgainWhenItsCacheExpires(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		got := backendLists(t, func(ctx context.Context, cs *mcp.ClientSession) {
			callForecast(ctx, cs)
			time.Sleep(time.Minute)
			callForecast(ctx, cs)
			time.Sleep(time.Minute)
			callForecast(ctx, cs)
		}, fastmcp.WithProxyCacheTTL(90*time.Second))
		if got != 2 {
			t.Fatalf("the backend listed %d times, want 2", got)
		}
	})
}

// manyTools lists more tools than a proxy reads from its backend.
type manyTools struct{ fastmcp.BaseMiddleware }

func (manyTools) OnListTools(context.Context, *mcp.ListToolsRequest, fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	tools := make([]*mcp.Tool, 10_001)
	for i := range tools {
		tools[i] = &mcp.Tool{Name: fmt.Sprintf("t%05d", i), InputSchema: map[string]any{"type": "object"}}
	}
	return &mcp.ListToolsResult{Tools: tools}, nil
}

func TestAProxyRefusesABackendListPastItsBound(t *testing.T) {
	t.Parallel()
	backend := fastmcp.New("many", fastmcp.WithMiddleware(manyTools{}))
	p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(backend.InMemory()))
	if _, err := p.ListTools(t.Context()); err == nil {
		t.Fatal("no error")
	}
}

// pagedTools returns a backend that lists n tools, one to a page.
func pagedTools(n int) *fastmcp.Server {
	s := fastmcp.New("paged", fastmcp.WithPageSize(1))
	for i := range n {
		fastmcp.AddTool(s, fmt.Sprintf("t%03d", i), func(context.Context, proxyNone) (string, error) { return "", nil })
	}
	return s
}

func TestAProxyReadsAtMost250PagesOfAList(t *testing.T) {
	t.Parallel()
	cases := map[int]bool{250: true, 251: false}
	for pages, accepted := range cases {
		t.Run(strconv.Itoa(pages), func(t *testing.T) {
			t.Parallel()
			p := fastmcp.NewProxyProvider(fastmcp.ProxyTransport(pagedTools(pages).InMemory()))
			tools, err := p.ListTools(t.Context())
			if (err == nil) != accepted || accepted && len(tools) != pages {
				t.Fatalf("got %d tools, %v", len(tools), err)
			}
		})
	}
}
