// Package responsecache records which requests may reuse a stored response.
package responsecache

import (
	"context"
	"sync/atomic"
)

// Scope identifies the server and middleware chain that accepted a request.
type Scope struct {
	ServerID   string
	Generation uint64

	parent *Scope
	bypass atomic.Bool
}

type scopeKey struct{}

// WithScope records the chain's scope for the middleware and dispatcher.
func WithScope(ctx context.Context, serverID string, generation uint64) context.Context {
	scope := &Scope{ServerID: serverID, Generation: generation, parent: From(ctx)}
	return context.WithValue(ctx, scopeKey{}, scope)
}

// From returns the current chain's scope, or nil outside a request.
func From(ctx context.Context) *Scope {
	scope, _ := ctx.Value(scopeKey{}).(*Scope)
	return scope
}

// PreventStorage excludes the response and any response that uses it.
// A tool can call another tool whose authorization changes between requests.
func PreventStorage(ctx context.Context) {
	for s := From(ctx); s != nil; s = s.parent {
		s.bypass.Store(true)
	}
}

// Bypassed reports whether a response depends on state outside the cache key.
func Bypassed(ctx context.Context) bool {
	scope := From(ctx)
	return scope != nil && scope.bypass.Load()
}
