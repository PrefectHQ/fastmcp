package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// keySet is a fake JWKS endpoint that serves a set of EC keys and counts
// the fetches.
type keySet struct {
	kids    []string
	err     error
	fetches int
}

func (k *keySet) fetch(context.Context) ([]byte, error) {
	k.fetches++
	if k.err != nil {
		return nil, k.err
	}
	keys := []any{}
	for _, kid := range k.kids {
		keys = append(keys, ecJWK(kid))
	}
	return json.Marshal(map[string]any{"keys": keys})
}

// ecJWK returns a P-256 public key as a JWK with kid.
func ecJWK(kid string) map[string]any {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		panic(err)
	}
	return map[string]any{
		"kty": "EC", "crv": "P-256", "kid": kid,
		"x": base64.RawURLEncoding.EncodeToString(point[1:33]),
		"y": base64.RawURLEncoding.EncodeToString(point[33:]),
	}
}

// cacheFor returns a cache of EC keys that fetches from set.
func cacheFor(set *keySet, interval time.Duration) *jwksCache {
	c := newJWKSCache(JWTOptions{JWKSURI: "https://idp.example.com/jwks", JWKSRefreshInterval: interval}, "EC")
	c.fetch = set.fetch
	return c
}

func TestJWKSKeysServeWithoutAFetchUntilTheyAreAnHourOld(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		set := &keySet{kids: []string{"a"}}
		c := cacheFor(set, 0)
		for _, wait := range []time.Duration{0, time.Minute, 58 * time.Minute, 2 * time.Minute} {
			time.Sleep(wait)
			if _, err := c.key(t.Context(), "a"); err != nil {
				t.Fatal(err)
			}
		}

		if set.fetches != 2 {
			t.Fatalf("fetched %d times, want 2", set.fetches)
		}
	})
}

func TestJWKSFetchesAgainForANewKeyAfterTheInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		set := &keySet{kids: []string{"a"}}
		c := cacheFor(set, 0)
		if _, err := c.key(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		set.kids = []string{"a", "b"}

		_, early := c.key(t.Context(), "b")
		time.Sleep(30 * time.Second)
		_, late := c.key(t.Context(), "b")

		if early == nil || late != nil || set.fetches != 2 {
			t.Fatalf("early %v, late %v, %d fetches", early, late, set.fetches)
		}
	})
}

func TestJWKSRateLimitsFailedFetches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		set := &keySet{err: errors.New("connection refused")}
		c := cacheFor(set, 10*time.Second)
		for range 5 {
			_, _ = c.key(t.Context(), "a")
		}
		time.Sleep(10 * time.Second)
		set.err, set.kids = nil, []string{"a"}

		_, err := c.key(t.Context(), "a")

		if err != nil || set.fetches != 2 {
			t.Fatalf("got %v after %d fetches", err, set.fetches)
		}
	})
}

func TestJWKSWithANegativeIntervalFetchesOnEveryMiss(t *testing.T) {
	t.Parallel()
	set := &keySet{kids: []string{"a"}}
	c := cacheFor(set, -1)
	for range 3 {
		_, _ = c.key(t.Context(), "unknown")
	}

	if set.fetches != 3 {
		t.Fatalf("fetched %d times, want 3", set.fetches)
	}
}

func TestJWKSKeepsTheKeysWhenARefreshFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		set := &keySet{kids: []string{"a"}}
		c := cacheFor(set, 0)
		if _, err := c.key(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		set.err = errors.New("HTTP 503")

		_, _ = c.key(t.Context(), "b")
		_, err := c.key(t.Context(), "a")
		if err != nil {
			t.Fatal(err)
		}
	})
}

// TestJWKSRefreshOutlivesTheCallersCancellation has the request that
// triggers a refresh end before the fetch, as a client that hangs up does.
// The fetch still completes, so the refresh slot it used is not wasted and
// the next token's key is there.
func TestJWKSRefreshOutlivesTheCallersCancellation(t *testing.T) {
	t.Parallel()
	set := &keySet{kids: []string{"a"}}
	c := cacheFor(set, time.Hour)
	c.fetch = func(ctx context.Context) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return set.fetch(ctx)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = c.key(cancelled, "unknown")

	_, err := c.key(t.Context(), "a")

	if err != nil || set.fetches != 1 {
		t.Fatalf("got %v after %d fetches", err, set.fetches)
	}
}

// TestJWKSServesCachedKeysDuringARefresh holds a refresh's fetch open and
// looks up a cached key meanwhile, which must not wait for the fetch: if it
// did, every goroutine in the bubble would block and synctest would fail
// the test.
func TestJWKSServesCachedKeysDuringARefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		set := &keySet{kids: []string{"a"}}
		c := cacheFor(set, -1)
		if _, err := c.key(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		defer close(release)
		c.fetch = func(ctx context.Context) ([]byte, error) {
			<-release
			return set.fetch(ctx)
		}
		go func() { _, _ = c.key(context.Background(), "unknown") }()
		synctest.Wait()

		_, err := c.key(t.Context(), "a")
		if err != nil {
			t.Fatal(err)
		}
	})
}

// TestJWKSRefreshesOnceForABurstOfANewKey sends a second token with a new
// key while the first one's refresh is fetching. The second waits for that
// fetch and uses its keys rather than fetching again.
func TestJWKSRefreshesOnceForABurstOfANewKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		set := &keySet{kids: []string{"new"}}
		c := cacheFor(set, -1)
		release := make(chan struct{})
		c.fetch = func(ctx context.Context) ([]byte, error) {
			<-release
			return set.fetch(ctx)
		}
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := c.key(t.Context(), "new")
				errs <- err
			}()
		}
		synctest.Wait()

		close(release)

		if err := errors.Join(<-errs, <-errs); err != nil || set.fetches != 1 {
			t.Fatalf("got %v after %d fetches", err, set.fetches)
		}
	})
}

// TestJWKSCallerThatHangsUpStopsWaiting holds a refresh's fetch open while
// a caller hangs up, either the caller whose token started the refresh or
// one queued behind it. That caller returns at once; the fetch finishes
// without it, and the next token finds the key.
func TestJWKSCallerThatHangsUpStopsWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before int
	}{
		{"the caller that started the refresh", 0},
		{"a caller queued behind the refresh", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				set := &keySet{kids: []string{"new"}}
				c := cacheFor(set, time.Hour)
				release := make(chan struct{})
				c.fetch = func(ctx context.Context) ([]byte, error) {
					<-release
					return set.fetch(ctx)
				}
				for range tc.before {
					go func() { _, _ = c.key(context.Background(), "new") }()
				}
				synctest.Wait()
				ctx, cancel := context.WithCancel(t.Context())
				errs := make(chan error, 1)
				go func() {
					_, err := c.key(ctx, "new")
					errs <- err
				}()
				synctest.Wait()

				cancel()
				synctest.Wait()

				if len(errs) != 1 {
					t.Fatal("the caller that hung up is still waiting for the fetch")
				}
				if err := <-errs; !errors.Is(err, context.Canceled) {
					t.Fatalf("got %v, want context.Canceled", err)
				}
				close(release)
				synctest.Wait()
				if _, err := c.key(t.Context(), "new"); err != nil || set.fetches != 1 {
					t.Fatalf("got %v after %d fetches", err, set.fetches)
				}
			})
		})
	}
}

// TestJWKSRefreshEndsAtItsOwnTimeout has the only caller hang up on a
// fetch that never answers. The fetch runs on without a waiter until
// jwksFetchTimeout and then stops, so a stuck endpoint holds one goroutine
// for a bounded time.
func TestJWKSRefreshEndsAtItsOwnTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := cacheFor(&keySet{}, time.Hour)
		ended := make(chan error, 1)
		c.fetch = func(ctx context.Context) ([]byte, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		start := time.Now()

		_, _ = c.key(ctx, "new")
		err := <-ended

		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != jwksFetchTimeout {
			t.Fatalf("the fetch ended with %v after %v", err, time.Since(start))
		}
	})
}
