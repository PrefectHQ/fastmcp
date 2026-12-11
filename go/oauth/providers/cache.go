package providers

import (
	"crypto/sha256"
	"maps"
	"slices"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// defaultMaxCacheSize is the number of verifications a verifier keeps when
// its options do not say, as in Python.
const defaultMaxCacheSize = 10000

// cacheSweepInterval is the least time between two sweeps of expired
// entries, so a busy cache does not sweep on every store.
const cacheSweepInterval = time.Minute

// tokenCache keeps successful verifications of opaque tokens for a while,
// with Python FastMCP's TokenCache rules, so a verifier that asks the
// provider's API does not ask on every request: an entry lives for the TTL
// or until its token expires, whichever is sooner; tokens are keyed by
// their SHA-256; and a full cache drops expired entries, then the oldest.
// A failure is never kept, so a passing outage does not keep refusing a
// good token. A nil cache keeps nothing.
type tokenCache struct {
	ttl     time.Duration
	maxSize int
	now     func() time.Time

	mu        sync.Mutex
	entries   map[[sha256.Size]byte]cacheEntry
	order     [][sha256.Size]byte
	lastSweep time.Time
}

type cacheEntry struct {
	token     fastmcp.VerifiedToken
	expiresAt time.Time
}

// newTokenCache returns a cache, or nil when ttl or maxSize turns caching
// off: a ttl of zero, or a maxSize below zero. A maxSize of zero means
// 10,000.
func newTokenCache(ttl time.Duration, maxSize int) *tokenCache {
	if ttl <= 0 || maxSize < 0 {
		return nil
	}
	if maxSize == 0 {
		maxSize = defaultMaxCacheSize
	}
	return &tokenCache{ttl: ttl, maxSize: maxSize, now: time.Now, entries: map[[sha256.Size]byte]cacheEntry{}, lastSweep: time.Now()}
}

// get returns a copy of the kept verification of token.
func (c *tokenCache) get(token string) (*fastmcp.VerifiedToken, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := sha256.Sum256([]byte(token))
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if entry.expiresAt.Before(c.now()) {
		c.remove(key)
		return nil, false
	}
	return cloneToken(entry.token), true
}

// put keeps a copy of a successful verification of token.
func (c *tokenCache) put(token string, verified *fastmcp.VerifiedToken) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	key := sha256.Sum256([]byte(token))
	expires := now.Add(c.ttl)
	if !verified.ExpiresAt.IsZero() && verified.ExpiresAt.Before(expires) {
		expires = verified.ExpiresAt
	}
	if !expires.After(now) {
		c.remove(key)
		return
	}
	if now.Sub(c.lastSweep) > cacheSweepInterval {
		c.sweep(now)
	}
	if _, ok := c.entries[key]; !ok {
		if len(c.entries) >= c.maxSize {
			c.sweep(now)
		}
		if len(c.entries) >= c.maxSize {
			c.remove(c.order[0])
		}
		c.order = append(c.order, key)
	}
	c.entries[key] = cacheEntry{token: *cloneToken(*verified), expiresAt: expires}
}

// sweep drops expired entries. The caller holds c.mu.
func (c *tokenCache) sweep(now time.Time) {
	c.lastSweep = now
	for key, entry := range c.entries {
		if entry.expiresAt.Before(now) {
			c.remove(key)
		}
	}
}

// remove drops one entry. The caller holds c.mu.
func (c *tokenCache) remove(key [sha256.Size]byte) {
	if _, ok := c.entries[key]; !ok {
		return
	}
	delete(c.entries, key)
	c.order = slices.DeleteFunc(c.order, func(k [sha256.Size]byte) bool { return k == key })
}

// cloneToken copies a verification deeply enough that a caller who changes
// its scopes or top-level claims does not change the kept one.
func cloneToken(t fastmcp.VerifiedToken) *fastmcp.VerifiedToken {
	t.Scopes = slices.Clone(t.Scopes)
	t.Claims = maps.Clone(t.Claims)
	return &t
}
