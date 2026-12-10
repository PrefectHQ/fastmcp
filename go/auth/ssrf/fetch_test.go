package ssrf

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// tlsServer starts a TLS server on a loopback address. Its certificate is
// valid for example.com, which the tests use as the URL's host.
func tlsServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// relaxed returns a Fetcher that resolves every host to srv's address,
// allows every address, and trusts srv's certificate, along with the
// https://example.com:<port> base URL that reaches srv through it.
func relaxed(srv *httptest.Server) (*Fetcher, string) {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	addr := netip.MustParseAddrPort(srv.Listener.Addr().String())
	f := &Fetcher{
		resolve: resolveTo(addr.Addr()),
		allow:   func(netip.Addr) bool { return true },
		rootCAs: pool,
		getenv:  env(nil),
	}
	return f, fmt.Sprintf("https://example.com:%d", addr.Port())
}

func TestFetchReturnsBody(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 1)
	srv := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- fmt.Sprintf("host=%s sni=%s path=%s auth=%q",
			r.Host, r.TLS.ServerName, r.URL.RequestURI(), r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"keys":[]}`))
	})
	f, base := relaxed(srv)
	withUser := strings.Replace(base, "https://", "https://user:secret@", 1)
	body, err := f.Fetch(t.Context(), withUser+"/jwks.json?kid=1#frag")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"keys":[]}` {
		t.Errorf("body = %q", body)
	}
	host := strings.TrimPrefix(base, "https://")
	if got, want := <-seen, "host="+host+` sni=example.com path=/jwks.json?kid=1 auth=""`; got != want {
		t.Errorf("server saw %q, want %q", got, want)
	}
}

func TestFetchAcceptsBodyAtTheCap(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 100)))
	})
	f, base := relaxed(srv)
	f.MaxSize = 100
	body, err := f.Fetch(t.Context(), base+"/doc")
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 100 {
		t.Errorf("len(body) = %d, want 100", len(body))
	}
}

func TestFetchResponseSendsHeadersAndAcceptsListedStatuses(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Host", r.Host)
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte("doc"))
	})
	f, base := relaxed(srv)
	header := http.Header{"If-None-Match": {`"v1"`}, "Host": {"evil.example"}}
	resp, err := f.FetchResponse(t.Context(), base+"/doc", header, http.StatusOK, http.StatusNotModified)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("StatusCode = %d, want 304", resp.StatusCode)
	}
	if got, want := resp.Header.Get("X-Seen-Host"), strings.TrimPrefix(base, "https://"); got != want {
		t.Errorf("server saw Host %q, want %q", got, want)
	}
	if resp.Header.Get("ETag") != `"v1"` || len(resp.Body) != 0 {
		t.Errorf("response = %+v, want an empty 304 with the ETag", resp)
	}
}

func TestFetchResponseRefusesStatusesNotListed(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	f, base := relaxed(srv)
	_, err := f.FetchResponse(t.Context(), base+"/doc", nil)
	if !errors.Is(err, ErrFetch) || err.Error() != "HTTP 304 fetching "+base+"/doc" {
		t.Errorf("FetchResponse error = %v, want HTTP 304 wrapping ErrFetch", err)
	}
}

func TestFetchFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{
			name:    "not found",
			handler: func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) },
			want:    "HTTP 404 fetching {url}",
		},
		{
			name: "content length over the cap",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "9000")
				_, _ = w.Write(make([]byte, 9000))
			},
			want: "Response too large: 9000 bytes (max 5120)",
		},
		{
			name: "chunked body over the cap",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				for range 10 {
					_, _ = w.Write(make([]byte, 1024))
					_ = http.NewResponseController(w).Flush()
				}
			},
			want: "Response too large: exceeded 5120 bytes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, base := relaxed(tlsServer(t, tt.handler))
			_, err := f.Fetch(t.Context(), base+"/doc")
			if !errors.Is(err, ErrFetch) || errors.Is(err, ErrUnsafeURL) {
				t.Fatalf("Fetch error = %v, want ErrFetch alone", err)
			}
			if want := strings.ReplaceAll(tt.want, "{url}", base+"/doc"); err.Error() != want {
				t.Errorf("Fetch error = %q, want %q", err, want)
			}
		})
	}
}

// TestFetchRefusesHugeResponseHeaders has the server send 128 KiB of
// headers, which MaxSize does not cover, and checks that the fetch stops
// at the header cap rather than holding them all.
func TestFetchRefusesHugeResponseHeaders(t *testing.T) {
	t.Parallel()
	f, base := relaxed(tlsServer(t, func(w http.ResponseWriter, _ *http.Request) {
		for i := range 8 {
			w.Header().Set(fmt.Sprintf("X-Pad-%d", i), strings.Repeat("x", 16<<10))
		}
		_, _ = w.Write([]byte(`{}`))
	}))

	_, err := f.Fetch(t.Context(), base+"/doc")

	if !errors.Is(err, ErrFetch) || !strings.Contains(err.Error(), "headers exceeded") {
		t.Fatalf("Fetch error = %v, want the header cap", err)
	}
}

// TestFetchReportsABodyCutShort has the server promise 100 bytes, send 10,
// and drop the connection.
func TestFetchReportsABodyCutShort(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write(make([]byte, 10))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	f, base := relaxed(srv)
	_, err := f.Fetch(t.Context(), base+"/doc")
	if !errors.Is(err, ErrFetch) || err.Error() != "Error fetching "+base+"/doc: unexpected EOF" {
		t.Errorf("Fetch error = %v, want unexpected EOF wrapping ErrFetch", err)
	}
}

func TestFetchDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var followed atomic.Bool
	srv := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	f, base := relaxed(srv)
	_, err := f.Fetch(t.Context(), base+"/start")
	if !errors.Is(err, ErrFetch) || err.Error() != "HTTP 302 fetching "+base+"/start" {
		t.Errorf("Fetch error = %v, want HTTP 302 wrapping ErrFetch", err)
	}
	if followed.Load() {
		t.Error("Fetch followed the redirect")
	}
}

func TestFetchTimesOutWaitingForTheServer(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := tlsServer(t, func(http.ResponseWriter, *http.Request) { <-release })
	// Cleanups run last first, so the handler returns before srv.Close
	// waits for it.
	t.Cleanup(func() { close(release) })
	f, base := relaxed(srv)
	f.Timeout = 50 * time.Millisecond
	_, err := f.Fetch(t.Context(), base+"/slow")
	if !errors.Is(err, ErrFetch) || err.Error() != "Timeout fetching "+base+"/slow" {
		t.Errorf("Fetch error = %v, want a timeout wrapping ErrFetch", err)
	}
}

func TestFetchStopsAtTheOverallTimeout(t *testing.T) {
	t.Parallel()
	f := &Fetcher{
		OverallTimeout: 20 * time.Millisecond,
		resolve: func(ctx context.Context, _ string) ([]netip.Addr, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		getenv: env(nil),
	}
	_, err := f.Fetch(t.Context(), "https://slow-dns.example.com/path")
	if !errors.Is(err, ErrFetch) || errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("Fetch error = %v, want ErrFetch alone", err)
	}
	if want := "Overall timeout exceeded: https://slow-dns.example.com/path"; err.Error() != want {
		t.Errorf("Fetch error = %q, want %q", err, want)
	}
}

func TestFetchReportsCallerCancellation(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(http.ResponseWriter, *http.Request) {})
	f, base := relaxed(srv)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := f.Fetch(ctx, base+"/doc")
	if !errors.Is(err, ErrFetch) || !errors.Is(err, context.Canceled) {
		t.Errorf("Fetch error = %v, want ErrFetch wrapping context.Canceled", err)
	}
}

// errRefused stands for a connection the network refused.
var errRefused = errors.New("connection refused")

// refusing returns a dial hook that refuses every connection to the
// addresses in refused and dials the rest.
func refusing(refused ...netip.Addr) func(context.Context, *net.Dialer, string, string) (net.Conn, error) {
	return func(ctx context.Context, d *net.Dialer, network, address string) (net.Conn, error) {
		if slices.Contains(refused, netip.MustParseAddrPort(address).Addr()) {
			return nil, errRefused
		}
		return d.DialContext(ctx, network, address)
	}
}

// documentation is an address the tests resolve to and refuse connections
// to; it is never dialed.
var documentation = netip.MustParseAddr("2001:db8::1")

func TestFetchFallsBackToTheNextAddress(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	f, base := relaxed(srv)
	f.resolve = resolveTo(documentation, netip.MustParseAddrPort(srv.Listener.Addr().String()).Addr())
	f.dial = refusing(documentation)
	body, err := f.Fetch(t.Context(), base+"/doc")
	if err != nil || string(body) != "ok" {
		t.Errorf("Fetch = %q, %v; want ok", body, err)
	}
}

func TestFetchReportsTheLastConnectionError(t *testing.T) {
	t.Parallel()
	srv := tlsServer(t, func(http.ResponseWriter, *http.Request) {})
	f, base := relaxed(srv)
	f.resolve = resolveTo(documentation)
	f.dial = refusing(documentation)
	_, err := f.Fetch(t.Context(), base+"/doc")
	if !errors.Is(err, ErrFetch) || !errors.Is(err, errRefused) || !strings.HasPrefix(err.Error(), "Error fetching "+base+"/doc: ") {
		t.Errorf("Fetch error = %v, want a connection error wrapping ErrFetch", err)
	}
}
