package fastmcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
)

// headerEcho returns a server whose tool "headers" returns the values of
// the headers the test looks at, as its request carried them.
func headerEcho() *fastmcp.Server {
	s := fastmcp.New("echo")
	fastmcp.AddTool(s, "headers", func(ctx context.Context, _ proxyNone) (string, error) {
		h := fastmcp.AllHeaders(ctx)
		seen := map[string]string{}
		for _, name := range []string{"Authorization", "Cookie", "X-Tenant", "Last-Event-Id", "Mcp-Name"} {
			if v := h.Get(name); v != "" {
				seen[name] = v
			}
		}
		out, err := json.Marshal(seen)
		return string(out), err
	})
	return s
}

// frontHeaders sets the headers a client sends to the proxy.
type frontHeaders map[string]string

func (h frontHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range h {
		req.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// backendSaw calls "headers" on a proxy to the echo backend, served over
// HTTP with opts, as a client that sends the headers front, and returns
// what the backend saw.
func backendSaw(t *testing.T, target func(backend string) fastmcp.ProxyTarget, front frontHeaders, opts ...fastmcp.ServerOption) map[string]string {
	t.Helper()
	proxy := fastmcp.NewProxy("proxy", target(backendURL(t, headerEcho())), opts...)
	srv := httptest.NewServer(proxy.Handler())
	t.Cleanup(srv.Close)
	c, err := client.Connect(t.Context(), client.HTTP(srv.URL, client.WithHTTPClient(&http.Client{Transport: front})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	res, err := c.CallTool(t.Context(), "headers", nil)
	if err != nil {
		t.Fatal(err)
	}
	var seen map[string]string
	if err := json.Unmarshal([]byte(textOf(t, res)), &seen); err != nil {
		t.Fatal(err)
	}
	return seen
}

// callerHeaders are what the tests' client sends the proxy.
var callerHeaders = frontHeaders{
	"Authorization": "Bearer front-token",
	"Cookie":        "session=front",
	"X-Tenant":      "acme",
}

func TestAProxyForwardsTheCallersHeadersToAURLBackend(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		target func(string) fastmcp.ProxyTarget
		opts   []fastmcp.ServerOption
		want   map[string]string
	}{
		"by default": {
			target: func(url string) fastmcp.ProxyTarget { return fastmcp.ProxyURL(url) },
			want:   map[string]string{"Authorization": "Bearer front-token", "X-Tenant": "acme", "Mcp-Name": "headers"},
		},
		"with a header of the proxy's own": {
			target: func(url string) fastmcp.ProxyTarget {
				return fastmcp.ProxyURL(url, fastmcp.WithBackendHeader("X-Tenant", "proxy"))
			},
			want: map[string]string{"Authorization": "Bearer front-token", "X-Tenant": "proxy", "Mcp-Name": "headers"},
		},
		"without forwarding": {
			target: func(url string) fastmcp.ProxyTarget {
				return fastmcp.ProxyURL(url, fastmcp.WithoutForwardedHeaders(), fastmcp.WithBackendHeader("Authorization", "Bearer backend"))
			},
			want: map[string]string{"Authorization": "Bearer backend", "Mcp-Name": "headers"},
		},
		"after the proxy verified the token": {
			target: func(url string) fastmcp.ProxyTarget { return fastmcp.ProxyURL(url) },
			opts: []fastmcp.ServerOption{fastmcp.WithAuth(&auth.StaticTokenVerifier{
				Tokens: map[string]auth.StaticToken{"front-token": {ClientID: "front"}},
			})},
			want: map[string]string{"X-Tenant": "acme", "Mcp-Name": "headers"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := backendSaw(t, tc.target, callerHeaders, tc.opts...); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithBackendHeaderRefusesTheTransportsHeaders(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Accept", "content-type", "Mcp-Session-Id"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			fastmcp.WithBackendHeader(name, "x")
		})
	}
}

// bigResults answers every tools/call with a JSON body of 2 MiB, and
// sends every other request to next.
func bigResults(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(body, &msg) != nil || msg.Method != "tools/call" {
			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		text := strings.Repeat("x", 2<<20)
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":%q}]}}`, msg.ID, text)
	})
}

func TestAProxyRefusesABackendResponseOverOneMebibyte(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 2<<20)
	backend := weatherServer()
	fastmcp.AddTool(backend, "big", func(context.Context, proxyNone) (string, error) { return big, nil })
	cases := map[string]http.Handler{
		"as JSON":   bigResults(backend.Handler()),
		"as events": backend.Handler(),
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(handler)
			t.Cleanup(srv.Close)
			cs := connect(t, fastmcp.NewProxy("proxy", fastmcp.ProxyURL(srv.URL)))
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "big"})
			if err != nil || !res.IsError {
				t.Fatalf("got %v, %v", res, err)
			}
		})
	}
}
