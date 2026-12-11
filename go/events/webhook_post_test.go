package events

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

// postTo POSTs a small body to url through w, signed with r's secret.
func postTo(w *Webhooks, r *receiver, url string) ([]byte, *deliveryFailure) {
	return w.post(context.Background(), url, r.secret, "msg_1", "sub_1", map[string]any{"type": "gap", "cursor": "<&>"})
}

func resolvesTo(addrs ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

func TestDeliveriesRefuseHostsThatResolveToPrivateAddresses(t *testing.T) {
	t.Parallel()
	failing := func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no such host") }
	cases := []struct {
		name    string
		url     string
		resolve func(context.Context, string) ([]netip.Addr, error)
	}{
		{"loopback", "https://example.com/hooks", resolvesTo("127.0.0.1")},
		{"private", "https://example.com/hooks", resolvesTo("10.0.0.7")},
		{"link-local", "https://example.com/hooks", resolvesTo("169.254.169.254")},
		{"IPv6 loopback", "https://example.com/hooks", resolvesTo("::1")},
		{"IPv4-mapped private", "https://example.com/hooks", resolvesTo("::ffff:192.168.1.1")},
		{"mixed", "https://example.com/hooks", resolvesTo("93.184.215.14", "10.0.0.7")},
		{"no addresses", "https://example.com/hooks", resolvesTo()},
		{"lookup fails", "https://example.com/hooks", failing},
		{"loopback literal", "https://127.0.0.1/hooks", nil},
		{"IPv6 literal", "https://[fe80::1]/hooks", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				w := webhooksTo(r)
				w.resolve = c.resolve
				_, failure := postTo(w, r, c.url)
				if failure == nil || failure.category != "connection_refused" || len(r.dialed) != 0 {
					t.Fatalf("failure = %v, dialed %v", failure, r.dialed)
				}
			})
		})
	}
}

// The system resolver runs outside a synctest bubble: it keeps state
// shared by the whole process.
func TestTheSystemResolverIsCheckedToo(t *testing.T) {
	t.Parallel()
	if _, failure := NewWebhooks().pinnedAddress(t.Context(), "localhost"); failure == nil || failure.category != "connection_refused" {
		t.Fatalf("failure = %v", failure)
	}
}

func TestPrivateAddressesAreReachableWhenAllowed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r, WithPrivateAddresses())
		w.resolve = resolvesTo("::ffff:127.0.0.1")
		if _, failure := postTo(w, r, "https://example.com/hooks"); failure != nil || r.dialed[0] != "127.0.0.1:443" {
			t.Fatalf("failure = %v, dialed %v", failure, r.dialed)
		}
	})
}

func TestADeliveryConnectsOnlyToTheCheckedAddress(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r)
		var host string
		r.handler = http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			host = req.Host + " " + req.Header.Get("Authorization")
		})
		if _, failure := postTo(w, r, "https://user:pass@example.com:8443/hooks"); failure != nil {
			t.Fatal(failure)
		}
		if r.dialed[0] != "93.184.215.14:8443" || host != "example.com:8443 " {
			t.Fatalf("dialed %v with Host and Authorization %q", r.dialed, host)
		}
	})
}

func TestADeliveryFollowsNoRedirects(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r)
		var paths []string
		r.handler = http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			paths = append(paths, req.URL.Path)
			http.Redirect(rw, req, "/elsewhere", http.StatusTemporaryRedirect)
		})
		_, failure := postTo(w, r, "https://example.com/hooks")
		if failure == nil || failure.category != "http_5xx" || len(paths) != 1 {
			t.Fatalf("failure = %v, paths %v", failure, paths)
		}
	})
}

func TestDeliveryFailuresAreCategorized(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		handler http.HandlerFunc
		tls     *tls.Config
		want    string
	}{
		{
			name:    "untrusted certificate",
			handler: func(http.ResponseWriter, *http.Request) {},
			tls:     &tls.Config{Time: func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }},
			want:    "tls_error",
		},
		{
			name: "no answer in time",
			handler: func(_ http.ResponseWriter, req *http.Request) {
				// The server notices the client hang up only once the body
				// is read.
				_, _ = io.ReadAll(req.Body)
				<-req.Context().Done()
			},
			want: "timeout",
		},
		{
			name: "answer cut short",
			handler: func(rw http.ResponseWriter, _ *http.Request) {
				hijacker, _ := rw.(http.Hijacker)
				conn, buf, _ := hijacker.Hijack()
				_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nshort")
				_ = buf.Flush()
				_ = conn.Close()
			},
			want: "connection_refused",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newReceiver(t)
				var opts []WebhookOption
				if c.tls != nil {
					opts = append(opts, WithWebhookTLS(c.tls))
				}
				w := webhooksTo(r, opts...)
				r.handler = c.handler
				if _, failure := postTo(w, r, "https://example.com/hooks"); failure == nil || failure.category != c.want {
					t.Fatalf("failure = %v, want %s", failure, c.want)
				}
			})
		})
	}
}

func TestATimeoutCoversTheWholeAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReceiver(t)
		w := webhooksTo(r, WithWebhookTimeout(time.Second))
		w.resolve = func(ctx context.Context, _ string) ([]netip.Addr, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		start := time.Now()
		_, failure := postTo(w, r, "https://example.com/hooks")
		if failure == nil || failure.category != "timeout" || time.Since(start) != time.Second {
			t.Fatalf("failure = %v after %v", failure, time.Since(start))
		}
	})
}
