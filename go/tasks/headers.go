package tasks

import (
	"context"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// checkTaskName checks the request's routing headers against the task it
// names, as the tasks extension extends SEP-2243's routing headers to
// taskId: over HTTP, a Mcp-Name header that names another task is a
// HeaderMismatch error (-32020), answered with HTTP status 400. A request
// without Mcp-Name passes, as Python FastMCP's tasks extension lets it:
// clients such as Python FastMCP's, and the base protocol's SDKs, do not
// send the header on tasks/* requests, which CheckRequestHeaders would
// refuse.
func checkTaskName(ctx context.Context, id string) error {
	if len(fastmcp.AllHeaders(ctx).Values("Mcp-Name")) == 0 {
		return nil
	}
	return fastmcp.CheckRequestHeaders(ctx, id, nil, nil)
}
