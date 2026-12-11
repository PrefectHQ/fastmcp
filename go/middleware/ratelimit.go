package middleware

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// RateLimitError is the error a rate limiting middleware returns for a
// request over the limit. It wraps a *jsonrpc.Error with code -32000, so
// the client gets that JSON-RPC error, and its message always reaches the
// client, whatever the server's masking.
type RateLimitError struct {
	err *jsonrpc.Error
}

func newRateLimitError(format string, args ...any) *RateLimitError {
	return &RateLimitError{err: &jsonrpc.Error{Code: codeServerError, Message: fmt.Sprintf(format, args...)}}
}

// Error returns the message the client gets.
func (e *RateLimitError) Error() string { return e.err.Message }

// Unwrap returns the JSON-RPC error that goes to the client.
func (e *RateLimitError) Unwrap() error { return e.err }

// ClientID names the client a request came from, for per-client rate
// limits. It is the key of one bucket or window. Requests that return the
// same ID share a limit. The default is one ID for every request. Derive
// the ID from something the server has verified, such as the access
// token's client ID; do not use [fastmcp.ClientID] data the client chooses
// itself, because a client could then pick a fresh limit on every request.
type ClientID func(ctx context.Context, method string, req mcp.Request) string

// RateLimitingOptions configures [RateLimitingMiddleware].
type RateLimitingOptions struct {
	// RequestsPerSecond is the sustained rate. Zero means 10.
	RequestsPerSecond float64
	// Burst is how many requests may arrive at once after a quiet
	// period: the size of the token bucket. Zero means twice
	// RequestsPerSecond, at least 1. It panics when negative.
	Burst int
	// ClientID names the client of a request, so each client gets its own
	// bucket. The default gives every request the same ID, so all
	// requests share one bucket.
	ClientID ClientID
	// Global applies one bucket to every request and ignores ClientID.
	// The message of its error says "Global rate limit exceeded".
	Global bool
}

// RateLimitingMiddleware refuses a request with a [*RateLimitError] when
// its client has used up its token bucket: it holds up to Burst tokens,
// refills at RequestsPerSecond, and spends one per request. It is Python
// FastMCP's RateLimitingMiddleware.
//
// Every request counts, server/discover included. Notifications are not
// requests and do not count.
// Buckets of clients that have been idle long enough to be full again are
// dropped, so a server with many short-lived clients does not keep
// them all.
type RateLimitingMiddleware struct {
	fastmcp.BaseMiddleware
	opts    RateLimitingOptions
	clients *limiterCache
}

// NewRateLimitingMiddleware returns a [RateLimitingMiddleware] configured
// by opts. It panics when RequestsPerSecond or Burst is negative.
func NewRateLimitingMiddleware(opts RateLimitingOptions) *RateLimitingMiddleware {
	if opts.RequestsPerSecond < 0 || opts.Burst < 0 {
		panic("middleware: NewRateLimitingMiddleware: RequestsPerSecond and Burst must not be negative")
	}
	if opts.RequestsPerSecond == 0 {
		opts.RequestsPerSecond = 10
	}
	if opts.Burst == 0 {
		opts.Burst = max(1, int(opts.RequestsPerSecond*2))
	}
	capacity, rate := float64(opts.Burst), opts.RequestsPerSecond
	idle := time.Duration(capacity / rate * float64(time.Second))
	return &RateLimitingMiddleware{
		opts: opts,
		clients: newLimiterCache(idle, func(now time.Time) limiter {
			return &tokenBucket{capacity: capacity, rate: rate, tokens: capacity, last: now}
		}),
	}
}

// OnRequest refuses the request when its client is over the limit.
func (m *RateLimitingMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	id := "global"
	if !m.opts.Global && m.opts.ClientID != nil {
		id = m.opts.ClientID(ctx, method, req)
	}
	if !m.clients.allow(id) {
		if m.opts.Global {
			return nil, newRateLimitError("Global rate limit exceeded")
		}
		return nil, newRateLimitError("Rate limit exceeded for client: %s", id)
	}
	return next(ctx, method, req)
}

// SlidingWindowRateLimitingOptions configures
// [SlidingWindowRateLimitingMiddleware].
type SlidingWindowRateLimitingOptions struct {
	// MaxRequests is how many requests a client may make in one window.
	// It must be positive.
	MaxRequests int
	// Window is the length of the window. Zero means one minute.
	Window time.Duration
	// ClientID names the client of a request. The default gives every
	// request the same ID, so all requests share one window.
	ClientID ClientID
}

// SlidingWindowRateLimitingMiddleware refuses a request with a
// [*RateLimitError] when its client has already made MaxRequests in the
// last Window. It tracks each request's time, so it limits more exactly than
// [RateLimitingMiddleware] and uses memory in proportion to MaxRequests for
// each client. It is Python FastMCP's SlidingWindowRateLimitingMiddleware.
type SlidingWindowRateLimitingMiddleware struct {
	fastmcp.BaseMiddleware
	opts    SlidingWindowRateLimitingOptions
	clients *limiterCache
}

// NewSlidingWindowRateLimitingMiddleware returns a
// [SlidingWindowRateLimitingMiddleware] configured by opts. It panics when
// MaxRequests is not positive or Window is negative.
func NewSlidingWindowRateLimitingMiddleware(opts SlidingWindowRateLimitingOptions) *SlidingWindowRateLimitingMiddleware {
	if opts.MaxRequests <= 0 || opts.Window < 0 {
		panic("middleware: NewSlidingWindowRateLimitingMiddleware: MaxRequests must be positive and Window must not be negative")
	}
	if opts.Window == 0 {
		opts.Window = time.Minute
	}
	return &SlidingWindowRateLimitingMiddleware{
		opts: opts,
		clients: newLimiterCache(opts.Window, func(time.Time) limiter {
			return &slidingWindow{max: opts.MaxRequests, window: opts.Window}
		}),
	}
}

// OnRequest refuses the request when its client is over the limit.
func (m *SlidingWindowRateLimitingMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	id := "global"
	if m.opts.ClientID != nil {
		id = m.opts.ClientID(ctx, method, req)
	}
	if !m.clients.allow(id) {
		return nil, newRateLimitError("Rate limit exceeded: %d requests per %s for client: %s", m.opts.MaxRequests, m.opts.Window, id)
	}
	return next(ctx, method, req)
}

// A limiter decides whether one request may run at now.
type limiter interface {
	allow(now time.Time) bool
}

// tokenBucket holds tokens that refill at a steady rate.
type tokenBucket struct {
	capacity, rate, tokens float64
	last                   time.Time
}

func (b *tokenBucket) allow(now time.Time) bool {
	b.tokens = math.Min(b.capacity, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// slidingWindow remembers when each recent request ran.
type slidingWindow struct {
	max    int
	window time.Duration
	times  []time.Time
}

func (w *slidingWindow) allow(now time.Time) bool {
	cutoff := now.Add(-w.window)
	expired := 0
	for expired < len(w.times) && w.times[expired].Before(cutoff) {
		expired++
	}
	w.times = w.times[:copy(w.times, w.times[expired:])]
	if len(w.times) >= w.max {
		return false
	}
	w.times = append(w.times, now)
	return true
}

// maxPrunedPerRequest bounds the work of dropping idle limiters in one
// request.
const maxPrunedPerRequest = 64

// A limiterCache holds one limiter per client ID and drops a limiter once
// its client has been idle for idle, when a new limiter would behave the
// same. Entries form a list from the least recently used, oldest, to the
// most recently used, newest.
type limiterCache struct {
	idle    time.Duration
	factory func(now time.Time) limiter

	mu             sync.Mutex
	entries        map[string]*cacheEntry
	oldest, newest *cacheEntry
}

type cacheEntry struct {
	id           string
	limiter      limiter
	used         time.Time
	older, newer *cacheEntry
}

func newLimiterCache(idle time.Duration, factory func(now time.Time) limiter) *limiterCache {
	return &limiterCache{idle: idle, factory: factory, entries: map[string]*cacheEntry{}}
}

// allow asks the limiter of id, creating it if there is none.
func (c *limiterCache) allow(id string) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(now)
	entry, ok := c.entries[id]
	if ok {
		c.unlink(entry)
	} else {
		entry = &cacheEntry{id: id, limiter: c.factory(now)}
		c.entries[id] = entry
	}
	entry.used = now
	c.linkNewest(entry)
	return entry.limiter.allow(now)
}

// prune drops idle limiters from the oldest end.
func (c *limiterCache) prune(now time.Time) {
	for range maxPrunedPerRequest {
		entry := c.oldest
		if entry == nil || now.Sub(entry.used) <= c.idle {
			return
		}
		c.unlink(entry)
		delete(c.entries, entry.id)
	}
}

func (c *limiterCache) unlink(e *cacheEntry) {
	if e.older != nil {
		e.older.newer = e.newer
	} else {
		c.oldest = e.newer
	}
	if e.newer != nil {
		e.newer.older = e.older
	} else {
		c.newest = e.older
	}
	e.older, e.newer = nil, nil
}

func (c *limiterCache) linkNewest(e *cacheEntry) {
	e.older = c.newest
	if c.newest != nil {
		c.newest.newer = e
	} else {
		c.oldest = e
	}
	c.newest = e
}
