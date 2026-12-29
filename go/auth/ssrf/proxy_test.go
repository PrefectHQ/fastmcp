package ssrf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// connectProxy starts an HTTP proxy that answers CONNECT for any host by
// tunneling to backend, and reports each CONNECT target on the returned
// channel.
func connectProxy(t *testing.T, backend string) (*httptest.Server, <-chan string) {
	t.Helper()
	targets := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		select {
		case targets <- r.Host:
		default:
		}
		up, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", backend)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() {
			_, _ = io.Copy(up, buf.Reader)
			_ = up.Close()
		}()
		_, _ = io.Copy(conn, up)
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv, targets
}

// proxied returns a Fetcher in proxy-trust mode with vars as its environment.
// Its resolver fails the test if called, and its address check is the real
// one, which would refuse the loopback proxy and backend if it ran.
func proxied(t *testing.T, backend *httptest.Server, vars map[string]string) (*Fetcher, string) {
	t.Helper()
	f, base := relaxed(backend)
	f.allow = nil
	f.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		t.Errorf("proxy-trust fetch resolved %s", host)
		return nil, errors.New("no DNS in proxy-trust mode")
	}
	f.getenv = env(vars)
	return f, base
}

func TestFetchGoesThroughTheTrustedProxy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		trust string
		env   func(proxy string) map[string]string
	}{
		{"HTTPS_PROXY", "true", func(p string) map[string]string { return map[string]string{"HTTPS_PROXY": p} }},
		{"https_proxy", "1", func(p string) map[string]string { return map[string]string{"https_proxy": p} }},
		{"ALL_PROXY", "yes", func(p string) map[string]string { return map[string]string{"ALL_PROXY": p} }},
		{"all_proxy", "On", func(p string) map[string]string { return map[string]string{"all_proxy": p} }},
		{"NO_PROXY ignored", "t", func(p string) map[string]string {
			return map[string]string{"HTTPS_PROXY": p, "NO_PROXY": "example.com", "no_proxy": "*"}
		}},
		{"HTTPS_PROXY before ALL_PROXY", "Y", func(p string) map[string]string {
			return map[string]string{"HTTPS_PROXY": p, "ALL_PROXY": "not a proxy"}
		}},
		{"https_proxy before all_proxy", "TRUE", func(p string) map[string]string {
			return map[string]string{"https_proxy": p, "all_proxy": "not a proxy"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seen := make(chan string, 1)
			backend := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
				seen <- r.Host
				_, _ = w.Write([]byte("ok"))
			})
			proxy, targets := connectProxy(t, backend.Listener.Addr().String())
			vars := tt.env(proxy.URL)
			vars["FASTMCP_SSRF_TRUST_PROXY"] = tt.trust
			f, base := proxied(t, backend, vars)

			body, err := f.Fetch(t.Context(), base+"/doc")
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != "ok" {
				t.Errorf("body = %q, want ok", body)
			}
			host := strings.TrimPrefix(base, "https://")
			if got := <-seen; got != host {
				t.Errorf("server saw Host %q, want %q", got, host)
			}
			if got := <-targets; got != host {
				t.Errorf("proxy was asked for %q, want %q", got, host)
			}
		})
	}
}

func TestFetchThroughTheProxyKeepsTheResponseChecks(t *testing.T) {
	t.Parallel()
	backend := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
	proxy, _ := connectProxy(t, backend.Listener.Addr().String())
	f, base := proxied(t, backend, map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "true", "HTTPS_PROXY": proxy.URL})
	_, err := f.Fetch(t.Context(), base+"/doc")
	if !errors.Is(err, ErrFetch) || err.Error() != "HTTP 404 fetching "+base+"/doc" {
		t.Errorf("Fetch error = %v, want HTTP 404 wrapping ErrFetch", err)
	}
}

// TestFetchReportsAnUnreachableProxy names a proxy whose connections the
// dial hook refuses.
func TestFetchReportsAnUnreachableProxy(t *testing.T) {
	t.Parallel()
	backend := tlsServer(t, func(http.ResponseWriter, *http.Request) {})
	proxy := fmt.Sprintf("http://[%s]:3128", documentation)
	f, base := proxied(t, backend, map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "true", "HTTPS_PROXY": proxy})
	f.dial = refusing(documentation)
	_, err := f.Fetch(t.Context(), base+"/doc")
	if !errors.Is(err, ErrFetch) || !strings.HasPrefix(err.Error(), "Error fetching "+base+"/doc: ") {
		t.Errorf("Fetch error = %v, want a connection error wrapping ErrFetch", err)
	}
}

func TestFetchChecksAddressesWhenTrustProxyIsOff(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"false", "0", "no", "off", "F", "N"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			f := &Fetcher{
				resolve: resolveTo(netip.MustParseAddr("10.0.0.1")),
				getenv:  env(map[string]string{"FASTMCP_SSRF_TRUST_PROXY": value, "HTTPS_PROXY": "http://proxy.internal:3128"}),
			}
			_, err := f.Fetch(t.Context(), "https://example.com/path")
			if !errors.Is(err, ErrUnsafeURL) || err.Error() != blockedMsg("10.0.0.1") {
				t.Errorf("Fetch error = %v, want the blocked-address refusal", err)
			}
		})
	}
}
