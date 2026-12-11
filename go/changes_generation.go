package fastmcp

import "context"

// countGeneration is a change bus listener that counts every change, so
// [ChangeGeneration] moves whenever what a request sees may have changed.
// It runs in the publisher's goroutine, so the count has moved by the time
// the call that made the change returns.
func (s *Server) countGeneration(changeSet) { s.generation.Add(1) }

// ChangeGeneration returns the current generation of the server running
// the request in ctx, or zero outside a request. Registering components,
// providers, middleware, transforms, or version filters advances it, as do
// changes to server visibility, writes to caller rules, the Notify methods,
// and changes forwarded from mounted servers.
//
// The generation counts changes this process observes. Expiring caller
// rules, writes by another replica, and changes made directly through
// [Server.MCP] leave it unchanged.
func ChangeGeneration(ctx context.Context) uint64 {
	s, err := ownerOf(ctx)
	if err != nil {
		return 0
	}
	return s.generation.Load()
}
