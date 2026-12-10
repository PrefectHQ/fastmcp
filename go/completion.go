package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// completionHandler returns the handler for completion/complete that [New]
// gives the SDK, or nil when the server completes nothing, which keeps the
// completions capability out of the discover result. Completion fills it
// in; the request still runs through the dispatcher's middleware first.
func (s *Server) completionHandler() func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
	return nil
}
