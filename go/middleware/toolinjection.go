package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/internal/schema"
)

// An InjectedTool is a tool that [ToolInjectionMiddleware] lists and
// calls: its definition, and the function that answers a call.
type InjectedTool struct {
	// Tool is the definition tools/list returns. The middleware shares
	// it between requests and never changes it, and neither may you.
	Tool *mcp.Tool
	// Call answers a tools/call for Tool. It decodes req's arguments.
	Call func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error)
	// Auth are the tool's own authorization checks, as
	// [fastmcp.RequireScopes] and the other checks give a registered
	// tool. A caller they deny does not see the tool and cannot call it,
	// and [fastmcp.AuthMiddleware] in the server applies as well.
	Auth []fastmcp.AuthCheck
}

// NewInjectedTool returns an [InjectedTool] that runs fn. The input schema
// comes from In as for [fastmcp.AddTool], and the arguments get their
// defaults and are validated before fn runs; a failure is a tool error
// that names the argument. An error from fn is not made into a tool
// result, because only the server's own tools get that: return
// [fastmcp.Errorf] for a message the model should see, and know that any
// other error goes to the client as an internal error, which
// [fastmcp.WithMaskErrorDetails] hides. NewInjectedTool panics when no
// schema can be built from In.
func NewInjectedTool[In any](name, description string, fn func(context.Context, In) (*fastmcp.ToolResult, error)) InjectedTool {
	input, err := schema.ForInput[In]()
	if err != nil {
		panic(fmt.Sprintf("middleware: injected tool %q: input schema: %v", name, err))
	}
	return InjectedTool{
		Tool: &mcp.Tool{Name: name, Description: description, InputSchema: input.JSON()},
		Call: func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
			var args In
			applied, err := input.Apply(req.Params.Arguments)
			if err == nil {
				err = json.Unmarshal(applied, &args)
			}
			if err != nil {
				return nil, fastmcp.Errorf("invalid arguments: %w", err)
			}
			res, err := fn(ctx, args)
			if err != nil {
				return nil, err
			}
			return res, nil
		},
	}
}

// ToolInjectionMiddleware lists tools that no component of the server
// provides and calls them when a client asks. It is Python FastMCP's
// ToolInjectionMiddleware.
//
// An injected tool takes a registered tool's place in the list when they
// share a name, and answers calls to that name, unless its own checks
// ([InjectedTool].Auth) hide it from the caller. When several injecting
// middleware provide a name, the one added first wins. A call to an
// injected tool is answered here without calling next, so middleware
// added after this one sees neither the call nor its result, and the
// server's extensions and masking of handler errors do not apply; see
// [NewInjectedTool]. Middleware added after this one does not see the
// injected tools in the list either.
//
// [fastmcp.LookupTool] does not find injected tools, because it lists
// the server's components without running middleware. [ToolInjectionMiddleware.Tool]
// finds them, for a middleware that must know about every tool.
type ToolInjectionMiddleware struct {
	fastmcp.BaseMiddleware
	tools []InjectedTool
}

// NewToolInjectionMiddleware returns a [ToolInjectionMiddleware] for
// tools. When two share a name, the last one wins, as in Python. It
// panics when a tool or its definition is nil.
func NewToolInjectionMiddleware(tools ...InjectedTool) *ToolInjectionMiddleware {
	byName := map[string]InjectedTool{}
	var order []string
	for _, t := range tools {
		if t.Tool == nil || t.Call == nil {
			panic("middleware: NewToolInjectionMiddleware: an injected tool has no definition or no Call")
		}
		if _, seen := byName[t.Tool.Name]; !seen {
			order = append(order, t.Tool.Name)
		}
		byName[t.Tool.Name] = t
	}
	m := &ToolInjectionMiddleware{}
	for _, name := range order {
		m.tools = append(m.tools, byName[name])
	}
	return m
}

// Tools returns the definitions of the injected tools, one for each
// name, in the order the names were first given. The tools are shared;
// do not change them.
func (m *ToolInjectionMiddleware) Tools() []*mcp.Tool {
	out := make([]*mcp.Tool, len(m.tools))
	for i, t := range m.tools {
		out[i] = t.Tool
	}
	return out
}

// Tool returns the injected tool with this name. It is Python's
// get_injected_tool. The tool is shared; do not change it.
func (m *ToolInjectionMiddleware) Tool(name string) (*mcp.Tool, bool) {
	t, ok := m.find(name)
	return t.Tool, ok
}

func (m *ToolInjectionMiddleware) find(name string) (InjectedTool, bool) {
	i := slices.IndexFunc(m.tools, func(t InjectedTool) bool { return t.Tool.Name == name })
	if i < 0 {
		return InjectedTool{}, false
	}
	return m.tools[i], true
}

// InjectedTool returns the tool this middleware serves under name, and
// false when it serves none or when the tool's own checks hide it from the
// request in ctx. It makes the middleware a [fastmcp.ToolInjector], so
// that a [fastmcp.AuthMiddleware] anywhere in the chain checks the tool a
// call reaches.
func (m *ToolInjectionMiddleware) InjectedTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	t, ok := m.find(name)
	if !ok {
		return nil, false
	}
	hidden, _ := fastmcp.CheckToolAccess(ctx, t.Tool, t.Auth...)
	return t.Tool, !hidden
}

// OnListTools adds the injected tools the caller may use, in place of
// registered tools of the same names. A tool the caller may not see is not
// added and does not replace the registered tool: the server then answers
// calls to that name. A tool that [fastmcp.AuthMiddleware] refuses is
// neither added nor left in the list as the registered tool, because a call
// to that name would be refused. The list it gets may be shared, so it
// builds a new one.
func (m *ToolInjectionMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	var added []*mcp.Tool
	replaced := map[string]bool{}
	for _, t := range m.tools {
		hidden, refusal := fastmcp.CheckToolAccess(ctx, t.Tool, t.Auth...)
		if hidden {
			continue
		}
		replaced[t.Tool.Name] = true
		if refusal == nil {
			added = append(added, t.Tool)
		}
	}
	out := *res
	out.Tools = make([]*mcp.Tool, 0, len(res.Tools)+len(added))
	for _, t := range res.Tools {
		if !replaced[t.Name] {
			out.Tools = append(out.Tools, t)
		}
	}
	out.Tools = append(out.Tools, added...)
	return &out, nil
}

// OnCallTool answers a call to an injected tool, unless the tool's checks
// hide it, when the server answers as if the middleware did not serve it,
// or a check or [fastmcp.AuthMiddleware] refuses the call.
func (m *ToolInjectionMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	t, ok := m.find(req.Params.Name)
	if !ok {
		return next(ctx, req)
	}
	hidden, err := fastmcp.CheckToolAccess(ctx, t.Tool, t.Auth...)
	if hidden {
		return next(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	return t.Call(ctx, req)
}
