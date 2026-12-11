package tasks

import (
	"context"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// A Forbidder is a [fastmcp.Provider] that may forbid tasks for some of its
// tools. A call of a tool its provider forbids tasks for runs at once, as
// a [Forbidden] tool's does, whatever mode the extension gives the tool:
// the provider knows the tool cannot run as a task, such as a tool it
// forwards to another server. Python FastMCP's proxy forbids tasks for the
// components it proxies.
//
// The extension asks the provider that serves the tool, through the
// namespaces, renames, and mounted servers it is served through, and
// passes the provider's own name for the tool.
type Forbidder interface {
	fastmcp.Provider
	ForbidsTasks(ctx context.Context, tool string) bool
}

// forbidden reports whether the provider that serves the tool name
// forbids tasks for it.
func forbidden(ctx context.Context, name string) bool {
	p, tool, ok := fastmcp.ToolProvider(ctx, name)
	if !ok {
		return false
	}
	f, ok := p.(Forbidder)
	return ok && f.ForbidsTasks(ctx, tool)
}
