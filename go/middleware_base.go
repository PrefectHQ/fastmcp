package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// BaseMiddleware implements every method of [Middleware] with a hook
// that calls next and returns what it returns, and a CheckResourceAccess
// that allows every read. Embed it in a middleware's type.
type BaseMiddleware struct{}

// OnMessage calls next.
func (BaseMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	return next(ctx, method, req)
}

// OnRequest calls next.
func (BaseMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	return next(ctx, method, req)
}

// OnNotification calls next.
func (BaseMiddleware) OnNotification(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	return next(ctx, method, req)
}

// OnDiscover calls next.
func (BaseMiddleware) OnDiscover(ctx context.Context, req *DiscoverRequest, next CallNext[*DiscoverRequest, *mcp.DiscoverResult]) (*mcp.DiscoverResult, error) {
	return next(ctx, req)
}

// OnCallTool calls next.
func (BaseMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return next(ctx, req)
}

// OnReadResource calls next.
func (BaseMiddleware) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	return next(ctx, req)
}

// OnGetPrompt calls next.
func (BaseMiddleware) OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	return next(ctx, req)
}

// OnListTools calls next.
func (BaseMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	return next(ctx, req)
}

// OnListResources calls next.
func (BaseMiddleware) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	return next(ctx, req)
}

// OnListResourceTemplates calls next.
func (BaseMiddleware) OnListResourceTemplates(ctx context.Context, req *mcp.ListResourceTemplatesRequest, next CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error) {
	return next(ctx, req)
}

// OnListPrompts calls next.
func (BaseMiddleware) OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	return next(ctx, req)
}

// OnComplete calls next.
func (BaseMiddleware) OnComplete(ctx context.Context, req *mcp.CompleteRequest, next CallNext[*mcp.CompleteRequest, *mcp.CompleteResult]) (*mcp.CompleteResult, error) {
	return next(ctx, req)
}

// CheckResourceAccess allows the read.
func (BaseMiddleware) CheckResourceAccess(context.Context, *mcp.ReadResourceRequest) error {
	return nil
}
