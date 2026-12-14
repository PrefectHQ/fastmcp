package tasks

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// AdvertiseTool returns the field that Python FastMCP lists for a tool
// that runs as a task, execution.taskSupport, as "optional" or "required"
// by the tool's mode. A [Forbidden] tool, a tool with no mode, and a tool
// whose provider is a [Forbidder] get none, as in Python. A mounted
// server's tool gets the mode its calls run by: the mode this extension
// gives it, or else the mode the mounted server's tasks extension gives
// it under the mounted server's name for it. AdvertiseTool makes the
// extension a [fastmcp.ToolAdvertiser].
func (e *Extension) AdvertiseTool(ctx context.Context, tool *mcp.Tool) map[string]any {
	s, ok := fastmcp.ServerFrom(ctx)
	if !ok {
		return nil
	}
	// The mode comes first: most tools have none, and then no provider
	// needs to be found.
	mode := modeAt(ctx, s, e, tool.Name)
	if mode != Optional && mode != Required || forbidden(ctx, tool.Name) {
		return nil
	}
	return map[string]any{"execution": map[string]any{"taskSupport": string(mode)}}
}

// modeAt returns the mode that s's tasks extension e, which is nil when s
// has none, gives s's tool name, or else the mode the mounted server that
// serves the tool gives it, as a call's offer passes from a server to the
// one mounted on it. It returns "" when no server on the way gives one.
func modeAt(ctx context.Context, s *fastmcp.Server, e *Extension, name string) Mode {
	if e != nil {
		if tc, ok := e.toolConfig(ctx, s, name); ok {
			return tc.mode
		}
	}
	child, inner, ok := s.MountedTool(ctx, name)
	if !ok {
		return ""
	}
	ext, _ := child.Extension(ExtensionID)
	childExt, _ := ext.(*Extension)
	return modeAt(ctx, child, childExt, inner)
}

// A task setting belongs to the tool below the transforms. A rename can
// take another tool's name without taking that tool's setting.
func (e *Extension) toolConfig(ctx context.Context, s *fastmcp.Server, name string) (toolConfig, bool) {
	if s != nil {
		if below, ok := s.ToolNameBeforeTransforms(ctx, name); ok {
			name = below
		}
	}
	tc, ok := e.cfg.tools[name]
	return tc, ok
}
