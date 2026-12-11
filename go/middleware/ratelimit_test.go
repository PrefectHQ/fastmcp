package middleware_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// limiter is what both rate limiting middleware are.
type limiter interface {
	OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
}

// admitted counts how many of n requests the limiter lets through.
func admitted(t *testing.T, m limiter, n int) int {
	t.Helper()
	count := 0
	for range n {
		if _, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), succeed); err == nil {
			count++
		}
	}
	return count
}

func TestRateLimitingAllowsABurstThenTheSustainedRate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 2, Burst: 3})

		if got := admitted(t, m, 5); got != 3 {
			t.Errorf("admitted %d of the first 5, want the burst of 3", got)
		}
		time.Sleep(time.Second)
		if got := admitted(t, m, 5); got != 2 {
			t.Errorf("admitted %d after one second, want 2", got)
		}
	})
}

func TestRateLimitingDefaultsToTenPerSecondWithATwentyBurst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{})

		if got := admitted(t, m, 30); got != 20 {
			t.Errorf("admitted %d, want the default burst of 20", got)
		}
	})
}

func TestRateLimitingAlwaysAdmitsOneRequestAfterAQuietPeriod(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.1})

		if got := admitted(t, m, 3); got != 1 {
			t.Errorf("admitted %d, want 1", got)
		}
	})
}

func TestRateLimitingKeepsABucketForEachClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{
			RequestsPerSecond: 1,
			Burst:             1,
			ClientID: func(_ context.Context, _ string, req mcp.Request) string {
				return toolName(req)
			},
		})
		call := func(client string) error {
			_, err := m.OnRequest(t.Context(), "tools/call", request(client, ""), succeed)
			return err
		}

		if err := call("ann"); err != nil {
			t.Fatal(err)
		}
		if err := call("bob"); err != nil {
			t.Fatalf("a second client was limited: %v", err)
		}
		err := call("ann")
		if err == nil || err.Error() != "Rate limit exceeded for client: ann" {
			t.Errorf("got %v, want the first client refused by name", err)
		}
	})
}

func TestRateLimitingGlobalLimitIgnoresTheClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{
			RequestsPerSecond: 1,
			Burst:             1,
			Global:            true,
			ClientID:          func(context.Context, string, mcp.Request) string { return "never asked" },
		})

		_, first := m.OnRequest(t.Context(), "tools/call", request("a", ""), succeed)
		_, second := m.OnRequest(t.Context(), "tools/call", request("b", ""), succeed)

		if first != nil || second == nil || second.Error() != "Global rate limit exceeded" {
			t.Errorf("got %v and %v, want the first admitted and the second refused globally", first, second)
		}
	})
}

func TestRateLimitingRefusesWithAJSONRPCErrorTheClientSees(t *testing.T) {
	t.Parallel()
	c := connect(t, []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
		middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 0.001, Burst: 1, Global: true}))

	// The client's connection spends the one token, on server/discover.
	_, err := c.CallTool(t.Context(), "echo", nil)

	var rpc *jsonrpc.Error
	if !errors.As(err, &rpc) || rpc.Code != -32000 || rpc.Message != "Global rate limit exceeded" {
		t.Errorf("got %v, want -32000 with the limit's message", err)
	}
}

func TestRateLimitErrorWrapsItsJSONRPCError(t *testing.T) {
	t.Parallel()
	m := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 1, Burst: 1, Global: true})
	admitted(t, m, 1)

	_, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), succeed)

	limited, ok := errors.AsType[*middleware.RateLimitError](err)
	if !ok {
		t.Fatalf("got %T, want a *RateLimitError", err)
	}
	if rpc, ok := errors.AsType[*jsonrpc.Error](limited); !ok || rpc.Code != -32000 {
		t.Errorf("unwrapped %v, want a -32000 *jsonrpc.Error", rpc)
	}
}

func TestSlidingWindowAdmitsMaxRequestsPerWindow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{
			MaxRequests: 3,
			Window:      10 * time.Second,
		})

		if got := admitted(t, m, 5); got != 3 {
			t.Errorf("admitted %d, want 3", got)
		}
		time.Sleep(6 * time.Second)
		if got := admitted(t, m, 1); got != 0 {
			t.Errorf("admitted %d after 6s, want 0: the first requests are still in the window", got)
		}
		time.Sleep(5 * time.Second)
		if got := admitted(t, m, 5); got != 3 {
			t.Errorf("admitted %d after the window passed, want 3", got)
		}
	})
}

func TestSlidingWindowDefaultsToAMinuteAndNamesItsLimitInTheError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{MaxRequests: 1})
		admitted(t, m, 1)

		_, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), succeed)

		if err == nil || err.Error() != "Rate limit exceeded: 1 requests per 1m0s for client: global" {
			t.Errorf("got %v", err)
		}
	})
}

func TestSlidingWindowKeepsAWindowForEachClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{
			MaxRequests: 1,
			ClientID: func(_ context.Context, _ string, req mcp.Request) string {
				return toolName(req)
			},
		})
		call := func(client string) error {
			_, err := m.OnRequest(t.Context(), "tools/call", request(client, ""), succeed)
			return err
		}

		first, other, again := call("ann"), call("bob"), call("ann")

		if first != nil || other != nil || again == nil || !strings.HasSuffix(again.Error(), "for client: ann") {
			t.Errorf("got %v, %v, %v", first, other, again)
		}
	})
}

func TestNewRateLimitingMiddlewarePanicsOnBadSettings(t *testing.T) {
	t.Parallel()
	tests := map[string]func(){
		"negative rate": func() {
			middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: -1})
		},
		"negative burst": func() { middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{Burst: -1}) },
		"no max requests": func() {
			middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{})
		},
		"negative window": func() {
			middleware.NewSlidingWindowRateLimitingMiddleware(middleware.SlidingWindowRateLimitingOptions{MaxRequests: 1, Window: -1})
		},
	}
	for name, build := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			build()
		})
	}
}
