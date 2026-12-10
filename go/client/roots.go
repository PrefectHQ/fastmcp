//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client

import "github.com/modelcontextprotocol/go-sdk/mcp"

// WithRoots sets the roots the client offers a server that asks for them.
// The client advertises the roots capability whenever this option is
// given, even with no roots, unless [WithCapabilities] already sets it.
// Protocol version 2026-07-28 has no roots list-changed notification: a
// server asks for the roots in each request that needs them, so a change
// takes effect on the server's next request. Change the roots afterward
// with [Client.AddRoots] and [Client.RemoveRoots].
func WithRoots(roots ...*mcp.Root) Option {
	return func(s *settings) {
		s.roots = append(s.roots, roots...)
		s.hasRoots = true
	}
}

// AddRoots adds roots to those the client offers, or replaces the roots
// with the same URIs. The client must have been given [WithRoots] for the
// server to ask for them. The server sees the change the next time it asks;
// nothing is sent now.
func (c *Client) AddRoots(roots ...*mcp.Root) { c.sdk.AddRoots(roots...) }

// RemoveRoots removes the roots with the given URIs. As with
// [Client.AddRoots], the server sees the change the next time it asks.
func (c *Client) RemoveRoots(uris ...string) { c.sdk.RemoveRoots(uris...) }
