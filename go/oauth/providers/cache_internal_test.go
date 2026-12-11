package providers

import (
	"sync"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// testClock is a time a test moves forward.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// clockedCache is a cache on a test clock.
func clockedCache(ttl time.Duration, maxSize int) (*tokenCache, *testClock) {
	clock := &testClock{now: time.Unix(1_000_000, 0)}
	c := newTokenCache(ttl, maxSize)
	c.now = clock.Now
	c.lastSweep = clock.Now()
	return c, clock
}

// cached reports which of tokens the cache holds.
func cached(c *tokenCache, tokens ...string) []bool {
	var held []bool
	for _, token := range tokens {
		_, ok := c.get(token)
		held = append(held, ok)
	}
	return held
}

func TestTokenCacheOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		ttl     time.Duration
		maxSize int
	}{
		{"no TTL", 0, 10},
		{"negative size", time.Minute, -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cache := newTokenCache(c.ttl, c.maxSize)
			cache.put("a", &fastmcp.VerifiedToken{Subject: "a"})
			if _, ok := cache.get("a"); ok || cache != nil {
				t.Error("an off cache kept a token")
			}
		})
	}
}

func TestTokenCacheDefaultSize(t *testing.T) {
	t.Parallel()
	if c := newTokenCache(time.Minute, 0); c.maxSize != defaultMaxCacheSize {
		t.Errorf("maxSize = %d", c.maxSize)
	}
}

func TestTokenCacheExpiresAtTheTTL(t *testing.T) {
	t.Parallel()
	c, clock := clockedCache(time.Minute, 10)
	c.put("a", &fastmcp.VerifiedToken{Subject: "a"})
	clock.advance(time.Minute)
	if _, ok := c.get("a"); !ok {
		t.Error("dropped at the TTL")
	}
	clock.advance(time.Second)
	if got := cached(c, "a", "a"); got[0] || got[1] || len(c.entries) != 0 || len(c.order) != 0 {
		t.Errorf("held = %v, entries = %d, order = %d", got, len(c.entries), len(c.order))
	}
}

func TestTokenCacheExpiresWithTheToken(t *testing.T) {
	t.Parallel()
	c, clock := clockedCache(time.Hour, 10)
	c.put("a", &fastmcp.VerifiedToken{ExpiresAt: clock.Now().Add(time.Minute)})
	c.put("expired", &fastmcp.VerifiedToken{ExpiresAt: clock.Now()})
	clock.advance(2 * time.Minute)
	if got := cached(c, "a", "expired"); got[0] || got[1] {
		t.Errorf("held = %v", got)
	}
}

func TestTokenCacheReplacesAnExpiredToken(t *testing.T) {
	t.Parallel()
	c, clock := clockedCache(time.Hour, 10)
	c.put("a", &fastmcp.VerifiedToken{})
	c.put("a", &fastmcp.VerifiedToken{ExpiresAt: clock.Now()})
	if got := cached(c, "a"); got[0] {
		t.Error("kept a token that has expired")
	}
}

func TestTokenCacheEvictsTheOldest(t *testing.T) {
	t.Parallel()
	c, _ := clockedCache(time.Hour, 2)
	c.put("a", &fastmcp.VerifiedToken{})
	c.put("b", &fastmcp.VerifiedToken{})
	c.put("b", &fastmcp.VerifiedToken{Subject: "b2"})
	c.put("c", &fastmcp.VerifiedToken{})
	if got := cached(c, "a", "b", "c"); got[0] || !got[1] || !got[2] {
		t.Errorf("held = %v", got)
	}
}

func TestTokenCacheSweepsExpiredBeforeEvicting(t *testing.T) {
	t.Parallel()
	c, clock := clockedCache(time.Hour, 2)
	c.put("a", &fastmcp.VerifiedToken{})
	c.put("short", &fastmcp.VerifiedToken{ExpiresAt: clock.Now().Add(time.Second)})
	clock.advance(2 * time.Second)
	c.put("c", &fastmcp.VerifiedToken{})
	if got := cached(c, "a", "c"); !got[0] || !got[1] {
		t.Errorf("held = %v", got)
	}
}

func TestTokenCacheSweepsEveryMinute(t *testing.T) {
	t.Parallel()
	c, clock := clockedCache(time.Hour, 10)
	c.put("short", &fastmcp.VerifiedToken{ExpiresAt: clock.Now().Add(time.Second)})
	clock.advance(2 * time.Minute)
	c.put("b", &fastmcp.VerifiedToken{})
	if len(c.entries) != 1 || len(c.order) != 1 {
		t.Errorf("entries = %d, order = %d", len(c.entries), len(c.order))
	}
}
