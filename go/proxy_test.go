package fastmcp_test

import (
	"net/http/httptest"
	"reflect"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// backendURL serves s over Streamable HTTP for the test and returns its
// URL.
func backendURL(t *testing.T, s *fastmcp.Server) string {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

// proxyTargets returns a target of each kind that reaches backend, except
// the command target, which proxy_command_test.go covers.
func proxyTargets(t *testing.T, backend *fastmcp.Server) map[string]fastmcp.ProxyTarget {
	t.Helper()
	return map[string]fastmcp.ProxyTarget{
		"url":       fastmcp.ProxyURL(backendURL(t, backend)),
		"transport": fastmcp.ProxyTransport(backend.InMemory()),
	}
}

func TestAProxyListsTheBackendsComponents(t *testing.T) {
	t.Parallel()
	for name, target := range proxyTargets(t, weatherServer()) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := listedNames(t, fastmcp.NewProxy("proxy", target))
			want := listedNames(t, weatherServer())
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestAProxyCallsReadsAndGetsThroughTheBackend(t *testing.T) {
	t.Parallel()
	for name, target := range proxyTargets(t, weatherServer()) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, tr := range fastmcptest.Transports() {
				t.Run(tr.Name, func(t *testing.T) {
					t.Parallel()
					c := tr.Connect(t, fastmcp.NewProxy("proxy", target))
					ctx := t.Context()
					tool, err := c.CallTool(ctx, "forecast", map[string]any{"city": "Oslo"})
					if err != nil {
						t.Fatal(err)
					}
					fixed, err := c.ReadResource(ctx, "data://cities")
					if err != nil {
						t.Fatal(err)
					}
					templated, err := c.ReadResource(ctx, "data://cities/Rome")
					if err != nil {
						t.Fatal(err)
					}
					prompt, err := c.GetPrompt(ctx, "brief", map[string]string{"city": "Kyiv"})
					if err != nil {
						t.Fatal(err)
					}
					got := []string{textOf(t, tool), fixed.Contents[0].Text, templated.Contents[0].Text, promptText(t, prompt, nil)}
					want := []string{"Sunny in Oslo", "London, Paris", "About Rome", "user: Brief Kyiv"}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("got %q, want %q", got, want)
					}
				})
			}
		})
	}
}

func TestAProxyReportsTheBackendsInstructionsWhenItHasNone(t *testing.T) {
	t.Parallel()
	backend := fastmcp.New("backend", fastmcp.WithInstructions("Ask about the weather."))
	gone := httptest.NewServer(nil)
	gone.Close()
	cases := map[string]struct {
		proxy *fastmcp.Server
		want  string
	}{
		"without its own":   {fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(backend.InMemory())), "Ask about the weather."},
		"with its own":      {fastmcp.NewProxy("proxy", fastmcp.ProxyTransport(backend.InMemory()), fastmcp.WithInstructions("Mine.")), "Mine."},
		"when it is not up": {fastmcp.NewProxy("proxy", fastmcp.ProxyURL(gone.URL)), ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := fastmcptest.Connect(t, tc.proxy).Instructions(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
