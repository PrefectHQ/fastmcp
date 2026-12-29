package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A ToolInjector is middleware that serves tools of its own, which no
// component of the server provides, such as Python FastMCP's
// ToolInjectionMiddleware. [AuthMiddleware] and a tool's own checks apply
// to an injected tool when the injector keeps this contract:
//
//   - InjectedTool returns the tool it serves under name, and false when it
//     serves none or when the tool's own checks hide it from the request
//     in ctx, as [CheckToolAccess] reports.
//   - Its OnListTools adds a tool only when [CheckToolAccess] returns
//     neither hidden nor an error.
//   - Its OnCallTool passes a call of a hidden tool on to next, as if it
//     did not serve the tool, and returns the error [CheckToolAccess]
//     returns in place of calling the tool.
//
// AuthMiddleware added before the injector finds its tools with
// InjectedTool, so it checks the tool a call reaches; AuthMiddleware added
// after the injector does not see its calls, which is why the injector
// checks them itself.
type ToolInjector interface {
	Middleware
	InjectedTool(ctx context.Context, name string) (*mcp.Tool, bool)
}

// CheckToolAccess reports whether the request in ctx may see and call
// tool, a tool that a [ToolInjector] serves. checks are the tool's own, as
// [Authorize] gives a component. hidden is true when they deny: the
// injector then acts as though it did not serve the tool. Otherwise err is
// the refusal of the first [AuthMiddleware] of the server that denies the
// tool, the error the client should get, or nil. Over stdio every check
// passes.
func CheckToolAccess(ctx context.Context, tool *mcp.Tool, checks ...AuthCheck) (hidden bool, err error) {
	if overStdio(ctx) {
		return false, nil
	}
	token, _ := AccessToken(ctx)
	if ok, _ := RunAuthChecks(ctx, AuthContext{Token: token, Component: tool}, checks...); !ok {
		return true, nil
	}
	state, ok := ctx.Value(chainKey{}).(*chainState)
	if !ok {
		return false, nil
	}
	for _, layer := range state.server.middlewareList() {
		if m, isAuth := layer.(*AuthMiddleware); isAuth {
			if err := m.authorize(ctx, "tool", tool.Name, true, tool); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// resolveTool returns the tool that a tools/call for name reaches: the
// tool of the first [ToolInjector] in the chain that serves name to the
// request in ctx, or else the server's own, as [LookupTool] finds it. An
// injector before m that serves name would have answered the call before
// it reached m, so every injector can be asked.
func resolveTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		for _, layer := range state.server.middlewareList() {
			if injector, isInjector := layer.(ToolInjector); isInjector {
				if tool, found := injector.InjectedTool(ctx, name); found {
					return tool, true
				}
			}
		}
	}
	return LookupTool(ctx, name)
}
