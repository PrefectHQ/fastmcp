package providers

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// descopeTransport answers every discovery request with status and body,
// once release is closed, and counts the requests.
type descopeTransport struct {
	calls   atomic.Int32
	release chan struct{}
	status  int
	body    string
}

func (d *descopeTransport) RoundTrip(*http.Request) (*http.Response, error) {
	d.calls.Add(1)
	<-d.release
	return &http.Response{StatusCode: d.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(d.body))}, nil
}

// descopeDiscovery returns scopes discovered through transport.
func descopeDiscovery(transport *descopeTransport) *descopeScopes {
	return &descopeScopes{
		url:    "https://api.descope.example/P2/.well-known/openid-configuration",
		client: &http.Client{Transport: transport},
		logger: slog.New(slog.DiscardHandler),
	}
}

func TestDescopeScopesCoalesceConcurrentFetches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := &descopeTransport{release: make(chan struct{}), status: http.StatusOK, body: `{"scopes_supported": ["openid"]}`}
		d := descopeDiscovery(transport)
		var discovered atomic.Int32
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if scopes, ok := d.get(context.Background()); ok && len(scopes) == 1 {
					discovered.Add(1)
				}
			})
		}
		synctest.Wait()
		close(transport.release)
		wg.Wait()
		if transport.calls.Load() != 1 || discovered.Load() != 5 {
			t.Errorf("fetches = %d, discovered = %d", transport.calls.Load(), discovered.Load())
		}
	})
}

func TestDescopeScopesBackOffAfterAFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := &descopeTransport{release: make(chan struct{}), status: http.StatusServiceUnavailable}
		close(transport.release)
		d := descopeDiscovery(transport)
		var fetches []int32
		for _, wait := range []time.Duration{0, 0, descopeRetryAfter - time.Second, time.Second} {
			time.Sleep(wait)
			_, _ = d.get(context.Background())
			fetches = append(fetches, transport.calls.Load())
		}
		if want := []int32{1, 1, 1, 2}; !slices.Equal(fetches, want) {
			t.Errorf("fetches = %v, want %v", fetches, want)
		}
	})
}

func TestDescopeScopesWaiterStopsWithItsRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := &descopeTransport{release: make(chan struct{}), status: http.StatusOK, body: `{"scopes_supported": []}`}
		d := descopeDiscovery(transport)
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = d.get(context.Background()) })
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, ok := d.get(ctx); ok {
			t.Error("a waiter whose request ended got scopes")
		}
		close(transport.release)
		wg.Wait()
		if _, ok := d.get(ctx); !ok || transport.calls.Load() != 1 {
			t.Errorf("after the fetch: discovered %v, fetches %d", ok, transport.calls.Load())
		}
	})
}
