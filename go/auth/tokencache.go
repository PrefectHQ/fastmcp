package auth

import (
	"crypto/sha256"
	"maps"
	"slices"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

const (
	defaultMaxCacheSize = 10000
	// cacheSweepInterval is the least time between two sweeps of expired
	// entries, so a busy cache does not sweep on every store.
	cacheSweepInterval = time.Minute
)

// tokenCache holds successful verifications for a while, with Python
// FastMCP's TokenCache rules: an entry lives for the TTL or until its
// token expires, whichever is sooner; tokens are keyed by their SHA-256;
// and a full cache drops expired entries, then the oldest. A failure is
// never cached, so a passing outage does not keep refusing a good token.
type tokenCache struct {
	ttl     time.Duration
	maxSize int

	mu        sync.Mutex
	entries   map[[sha256.Size]byte]cacheEntry
	order     [][sha256.Size]byte
	lastSweep time.Time
}

type cacheEntry struct {
	token     fastmcp.VerifiedToken
	expiresAt time.Time
}

// newTokenCache returns a cache, or nil, which caches nothing, when ttl is
// zero.
func newTokenCache(ttl time.Duration, maxSize int) *tokenCache {
	if ttl <= 0 {
		return nil
	}
	if maxSize <= 0 {
		maxSize = defaultMaxCacheSize
	}
	return &tokenCache{ttl: ttl, maxSize: maxSize, entries: map[[sha256.Size]byte]cacheEntry{}, lastSweep: time.Now()}
}

// get returns a copy of the cached verification of token.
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
	if entry.expiresAt.Before(time.Now()) {
		c.remove(key)
		return nil, false
	}
	return copyToken(entry.token), true
}

// set caches a copy of a successful verification of token.
func (c *tokenCache) set(token string, result *fastmcp.VerifiedToken) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := sha256.Sum256([]byte(token))
	now := time.Now()
	expiresAt := now.Add(c.ttl)
	if !result.ExpiresAt.IsZero() && result.ExpiresAt.Before(expiresAt) {
		expiresAt = result.ExpiresAt
	}
	if !expiresAt.After(now) {
		c.remove(key)
		return
	}
	if now.Sub(c.lastSweep) > cacheSweepInterval {
		c.sweep(now)
		c.lastSweep = now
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
	c.entries[key] = cacheEntry{token: *copyToken(*result), expiresAt: expiresAt}
}

func (c *tokenCache) sweep(now time.Time) {
	for key, entry := range c.entries {
		if entry.expiresAt.Before(now) {
			c.remove(key)
		}
	}
}

func (c *tokenCache) remove(key [sha256.Size]byte) {
	if _, ok := c.entries[key]; !ok {
		return
	}
	delete(c.entries, key)
	c.order = slices.DeleteFunc(c.order, func(k [sha256.Size]byte) bool { return k == key })
}

// copyToken copies a token deeply enough that a caller who changes the
// copy's scopes or claims does not change the cached entry.
func copyToken(t fastmcp.VerifiedToken) *fastmcp.VerifiedToken {
	t.Scopes = slices.Clone(t.Scopes)
	t.Claims, _ = deepCopy(t.Claims).(map[string]any)
	return &t
}

// deepCopy copies decoded JSON.
func deepCopy(value any) any {
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return v
		}
		out := maps.Clone(v)
		for k, item := range out {
			out[k] = deepCopy(item)
		}
		return out
	case []any:
		out := slices.Clone(v)
		for i, item := range out {
			out[i] = deepCopy(item)
		}
		return out
	}
	return value
}
