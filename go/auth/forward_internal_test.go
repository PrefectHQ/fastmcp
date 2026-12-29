package auth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// upstream is metadata that answers or fails, and counts the fetches.
type upstream struct {
	body    string
	err     error
	fetches int
}

func (u *upstream) fetch(context.Context, string) ([]byte, error) {
	u.fetches++
	return []byte(u.body), u.err
}

// forwarderFor returns a forwarder of up's metadata.
func forwarderFor(up *upstream) *metadataForwarder {
	f := newMetadataForwarder(RemoteAuthOptions{AuthorizationServerMetadataURLs: []string{"https://login.example.com/meta"}})
	f.fetch = up.fetch
	return f
}

// get returns the status and body f answers a GET with.
func (f *metadataForwarder) get() (int, string) {
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	return rec.Code, rec.Body.String()
}

func TestForwardedMetadataIsCachedForFiveMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		up := &upstream{body: `{"issuer": "https://login.example.com"}`}
		f := forwarderFor(up)
		for _, wait := range []time.Duration{0, 4 * time.Minute, 2 * time.Minute} {
			time.Sleep(wait)
			if status, body := f.get(); status != http.StatusOK || body != `{"issuer":"https://login.example.com"}` {
				t.Fatalf("got %d %q", status, body)
			}
		}

		if up.fetches != 2 {
			t.Fatalf("fetched %d times, want 2", up.fetches)
		}
	})
}

func TestForwardedMetadataWaitsFiveSecondsAfterAFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		up := &upstream{err: errors.New("connection refused")}
		f := forwarderFor(up)
		_, first := f.get()
		_, early := f.get()
		time.Sleep(5 * time.Second)
		up.err, up.body = nil, `{}`
		status, _ := f.get()

		want := `{"error":"server_error","error_description":"Failed to fetch authorization server metadata"}`
		if first != want || early != want || status != http.StatusOK || up.fetches != 2 {
			t.Fatalf("got %q then %q, then %d after %d fetches", first, early, status, up.fetches)
		}
	})
}

// TestForwardedMetadataLogsWhatItKeepsFromTheClient has the upstream fail
// with an error that names an internal address. The client, who need not
// be signed in, gets a 500 without it, and the server's log gets it.
func TestForwardedMetadataLogsWhatItKeepsFromTheClient(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	f := newMetadataForwarder(RemoteAuthOptions{
		AuthorizationServerMetadataURLs: []string{"https://login.example.com/meta"},
		Logger:                          slog.New(slog.NewTextHandler(&logs, nil)),
	})
	f.fetch = (&upstream{err: errors.New("dial tcp 10.0.0.7:443: connection refused")}).fetch

	status, body := f.get()

	want := `{"error":"server_error","error_description":"Failed to fetch authorization server metadata"}`
	if status != http.StatusInternalServerError || body != want || !strings.Contains(logs.String(), "10.0.0.7:443") {
		t.Fatalf("got %d %q, and logged %q", status, body, logs.String())
	}
}

func TestForwardedMetadataServesTheLastDocumentWhenARefreshFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		up := &upstream{body: `{"issuer": "a"}`}
		f := forwarderFor(up)
		f.get()
		time.Sleep(6 * time.Minute)
		up.err = errors.New("HTTP 503")
		_, failed := f.get()
		_, retrying := f.get()

		if failed != `{"issuer":"a"}` || retrying != failed || up.fetches != 2 {
			t.Fatalf("got %q and %q after %d fetches", failed, retrying, up.fetches)
		}
	})
}

// TestForwardedMetadataFetchOutlivesTheCallersCancellation has the first
// request end before the fetch, as a client that hangs up does. The next
// client still gets the document, not the retry window's 500.
func TestForwardedMetadataFetchOutlivesTheCallersCancellation(t *testing.T) {
	t.Parallel()
	up := &upstream{body: `{"issuer": "a"}`}
	f := forwarderFor(up)
	f.fetch = func(ctx context.Context, url string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return up.fetch(ctx, url)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	f.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(cancelled, http.MethodGet, "/", nil))

	status, body := f.get()

	if status != http.StatusOK || body != `{"issuer":"a"}` {
		t.Fatalf("got %d %q", status, body)
	}
}

// TestForwardedMetadataFetchesOnceForABurst sends a second request while
// the first one's fetch is running. The second waits for that fetch and
// serves its document rather than fetching again.
func TestForwardedMetadataFetchesOnceForABurst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		up := &upstream{body: `{"issuer": "a"}`}
		f := forwarderFor(up)
		release := make(chan struct{})
		f.fetch = func(ctx context.Context, url string) ([]byte, error) {
			<-release
			return up.fetch(ctx, url)
		}
		bodies := make(chan string, 2)
		for range 2 {
			go func() {
				_, body := f.get()
				bodies <- body
			}()
		}
		synctest.Wait()

		close(release)

		if a, b := <-bodies, <-bodies; a != `{"issuer":"a"}` || b != a || up.fetches != 1 {
			t.Fatalf("got %q and %q after %d fetches", a, b, up.fetches)
		}
	})
}

// TestForwardedMetadataCallerThatHangsUpStopsWaiting holds a fetch open
// while a request ends, either the request that started the fetch or one
// queued behind it. That request returns at once; the fetch finishes
// without it, and the next request gets the document.
func TestForwardedMetadataCallerThatHangsUpStopsWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before int
	}{
		{"the request that started the fetch", 0},
		{"a request queued behind the fetch", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				up := &upstream{body: `{"issuer": "a"}`}
				f := forwarderFor(up)
				release := make(chan struct{})
				f.fetch = func(ctx context.Context, url string) ([]byte, error) {
					<-release
					return up.fetch(ctx, url)
				}
				for range tc.before {
					go f.get()
				}
				synctest.Wait()
				ctx, cancel := context.WithCancel(t.Context())
				answered := make(chan int, 1)
				go func() {
					rec := httptest.NewRecorder()
					f.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
					answered <- rec.Code
				}()
				synctest.Wait()

				cancel()
				synctest.Wait()

				if len(answered) != 1 {
					t.Fatal("the request that ended is still waiting for the fetch")
				}
				close(release)
				synctest.Wait()
				if status, body := f.get(); status != http.StatusOK || body != `{"issuer":"a"}` || up.fetches != 1 {
					t.Fatalf("got %d %q after %d fetches", status, body, up.fetches)
				}
			})
		})
	}
}

// TestForwardedMetadataFetchEndsAtItsOwnTimeout has the only request end
// while the upstream never answers. The fetch runs on without a waiter
// until forwardedMetadataTimeout and then stops, so a stuck upstream holds
// one goroutine for a bounded time.
func TestForwardedMetadataFetchEndsAtItsOwnTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := forwarderFor(&upstream{})
		ended := make(chan error, 1)
		f.fetch = func(ctx context.Context, _ string) ([]byte, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		start := time.Now()

		f.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
		err := <-ended

		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != forwardedMetadataTimeout {
			t.Fatalf("the fetch ended with %v after %v", err, time.Since(start))
		}
	})
}
