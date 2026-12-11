//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client

import (
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrRootNotFile is wrapped by the error of a root whose URI does not
// start with file://, which protocol version 2026-07-28 requires of every
// root.
var ErrRootNotFile = errors.New("a root's URI must be a file:// URI")

// WithRoots sets the roots the client offers a server that asks for them.
// The client advertises the roots capability whenever this option is
// given, even with no roots, unless [WithCapabilities] already sets it.
// Protocol version 2026-07-28 has no roots list-changed notification: a
// server asks for the roots in each request that needs them, so a change
// takes effect on the server's next request. Change the roots afterward
// with [Client.AddRoots] and [Client.RemoveRoots]. [Connect] returns an
// error that wraps [ErrRootNotFile] when a root's URI is not a file://
// URI.
func WithRoots(roots ...*mcp.Root) Option {
	return func(s *settings) {
		if err := checkRoots(roots); err != nil && s.err == nil {
			s.err = err
		}
		s.roots = append(s.roots, roots...)
		s.hasRoots = true
	}
}

// checkRoots returns an error that wraps [ErrRootNotFile] for the first
// root whose URI is not a file:// URI.
func checkRoots(roots []*mcp.Root) error {
	for _, root := range roots {
		if !strings.HasPrefix(root.URI, "file://") {
			return fmt.Errorf("client: root %q: %w", root.URI, ErrRootNotFile)
		}
	}
	return nil
}

// AddRoots adds roots to those the client offers, or replaces the roots
// with the same URIs. The client must have been given [WithRoots] for the
// server to ask for them. The server sees the change the next time it asks;
// nothing is sent now. It adds none of them, and returns an error that
// wraps [ErrRootNotFile], when a root's URI is not a file:// URI.
func (c *Client) AddRoots(roots ...*mcp.Root) error {
	if err := checkRoots(roots); err != nil {
		return err
	}
	c.sdk.AddRoots(roots...)
	return nil
}

// RemoveRoots removes the roots with the given URIs. As with
// [Client.AddRoots], the server sees the change the next time it asks.
func (c *Client) RemoveRoots(uris ...string) { c.sdk.RemoveRoots(uris...) }
