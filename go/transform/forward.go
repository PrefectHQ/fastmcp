package transform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// Forward calls the tool a [ToolConfig] changes, from its Fn. Python
// FastMCP's forward and forward_raw. Fn gets one for each call; the zero
// Forward calls nothing and panics.
type Forward struct {
	shaped *shapedTool
	parent fastmcp.ToolCallHandler
	req    *mcp.CallToolRequest
}

// Call calls the tool with args by their new names: it refuses an
// argument the changed tool does not have and a missing required one,
// maps each name back to the tool's, and adds the values of hidden
// arguments. Python FastMCP's forward.
func (f Forward) Call(ctx context.Context, args map[string]any) (*fastmcp.ToolResult, error) {
	return asToolResult(f.forward(ctx, args))
}

// CallRaw calls the tool with args by the tool's own names, unchecked and
// unchanged. Python FastMCP's forward_raw.
func (f Forward) CallRaw(ctx context.Context, args map[string]any) (*fastmcp.ToolResult, error) {
	return asToolResult(f.send(ctx, args))
}

// forward maps args to the tool's names and calls it.
func (f Forward) forward(ctx context.Context, args map[string]any) (mcp.Result, error) {
	var unknown []string
	for name := range args {
		if _, ok := f.shaped.toParent[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fastmcp.Errorf("unexpected arguments: %s", strings.Join(unknown, ", "))
	}
	var missing []string
	for _, name := range f.shaped.required {
		if _, ok := args[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fastmcp.Errorf("missing required arguments: %s", strings.Join(missing, ", "))
	}
	out := make(map[string]any, len(args)+len(f.shaped.hidden))
	for name, value := range args {
		out[f.shaped.toParent[name]] = value
	}
	for name, arg := range f.shaped.hidden {
		if arg.DefaultFunc != nil {
			out[name] = arg.DefaultFunc()
		} else {
			out[name] = arg.Default
		}
	}
	return f.send(ctx, out)
}

// send calls the tool with args as they are, in a copy of the request
// that keeps everything but the name and the arguments.
func (f Forward) send(ctx context.Context, args map[string]any) (mcp.Result, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("transform: tool %q: arguments: %w", f.shaped.parentName, err)
	}
	params := *f.req.Params
	params.Name = f.shaped.parentName
	params.Arguments = raw
	req := *f.req
	req.Params = &params
	return f.parent(ctx, &req)
}

// asToolResult returns a tool's result as a [fastmcp.ToolResult], which
// is what a tool's call returns unless an extension makes it another.
func asToolResult(res mcp.Result, err error) (*fastmcp.ToolResult, error) {
	if err != nil {
		return nil, err
	}
	typed, ok := res.(*fastmcp.ToolResult)
	if !ok {
		return nil, fmt.Errorf("transform: the tool returned a %T, not a tool result", res)
	}
	return typed, nil
}

// call returns the handler of the changed tool: it validates the
// arguments against the changed schema and fills in their defaults, then
// runs fn, or forwards them when fn is nil.
func (sh *shapedTool) call(fn func(context.Context, map[string]any, Forward) (*fastmcp.ToolResult, error), parent fastmcp.Tool) fastmcp.ToolCallHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		applied, err := sh.input.Apply(req.Params.Arguments)
		if err != nil {
			return nil, fastmcp.Errorf("invalid arguments: %w", err)
		}
		// Numbers stay as written, so a large integer reaches the tool
		// unchanged.
		dec := json.NewDecoder(bytes.NewReader(applied))
		dec.UseNumber()
		var args map[string]any
		// Apply returns the arguments as one JSON object, which decodes.
		_ = dec.Decode(&args)
		f := Forward{shaped: sh, parent: parent.Call, req: req}
		if fn == nil {
			return f.forward(ctx, args)
		}
		res, err := fn(ctx, args, f)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return &fastmcp.ToolResult{Content: []mcp.Content{}}, nil
		}
		return res, nil
	}
}
