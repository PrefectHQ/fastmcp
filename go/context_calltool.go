package fastmcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// CallTool calls the tool name on this server with args, as a client's
// tools/call would: through the middleware chain and the server's
// transforms, to its own tools and then its providers. It is Python
// FastMCP's FastMCP.call_tool, for a handler that calls another tool,
// such as the call_tool proxy of a search transform. args is anything
// that marshals to a JSON object, or nil for no arguments.
//
// It returns the errors [ReadResource] does, with [ErrNotFound] for an
// unknown tool, and passes a tool's input requests on as [ReadResource]
// does.
//
// In a tool that a provider's transform serves ([WithTransforms]), it
// calls the provider's tools, by the names the transform sees, without the
// server's middleware, as [ListTools] there lists them. A tool that fails returns its error, not a result with
// isError set, because the server makes that result only for its client.
func CallTool(ctx context.Context, name string, args any) (*mcp.CallToolResult, error) {
	var raw json.RawMessage
	if args != nil {
		var err error
		if raw, err = json.Marshal(args); err != nil {
			return nil, fmt.Errorf("fastmcp: CallTool %q: arguments: %w", name, err)
		}
	}
	responses, state := innerRound(ctx, "tools/call", name)
	params := &mcp.CallToolParamsRaw{Name: name, Arguments: raw, InputResponses: responses, RequestState: state}
	if scope, ok := scopeOf(ctx); ok {
		res, err := scope.callTool(ctx, params)
		if err == nil && len(res.InputRequests) > 0 {
			return nil, askThrough(ctx, "tools/call", name, res.InputRequests, res.RequestState)
		}
		return res, err
	}
	res, err := serveInProcess[*mcp.CallToolResult](ctx, "tools/call",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.CallToolRequest{Session: ss, Extra: extra, Params: params}
		})
	if err == nil && len(res.InputRequests) > 0 {
		return nil, askThrough(ctx, "tools/call", name, res.InputRequests, res.RequestState)
	}
	return res, notFound(err, fmt.Sprintf("unknown tool %q", name))
}
