package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolBelow returns the tool that ts serve as name, and the name it has
// below them, where lookup finds it. It returns false when ts serve no
// such tool, or serve one of their own that is no tool below them, such
// as a search transform's search_tools: a transform's own tool asks
// lookup nothing, so the name it asked last is the tool's.
func toolBelow(ctx context.Context, ts []Transform, name string, lookup GetToolFunc) (Tool, string, bool) {
	var below string
	asked := false
	tool, ok := toolChain(ts, func(ctx context.Context, n string) (Tool, bool) {
		below, asked = n, true
		return lookup(ctx, n)
	})(ctx, name)
	return tool, below, ok && asked && tool.Definition != nil
}

// toolNameBelow returns the name, below the server's transforms, of the
// tool they serve as name, as a tools/call reaches it: false for a tool
// the caller may not use, and for a transform's own tool.
func (s *Server) toolNameBelow(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) (string, bool) {
	ts := s.currentTransforms()
	if len(ts) == 0 {
		return name, true
	}
	ctx = s.asAlias(ctx, name)
	tool, below, ok := toolBelow(ctx, ts, name, s.ownTools(session, extra, nil))
	if !ok || tool.denied(ctx) || s.hiddenAsServed(ctx, tool.Definition) {
		return "", false
	}
	return below, true
}

// toolOwner follows a tool that the provider's transforms serve to the
// tool of the provider below them.
func (p *transformedProvider) toolOwner(ctx context.Context, name string, path *toolPath) bool {
	_, below, ok := toolBelow(ctx, p.transforms, name, func(ctx context.Context, n string) (Tool, bool) {
		def, found := listedTool(ctx, p.inner, n)
		return Tool{Definition: def}, found
	})
	return ok && follow(ctx, p.inner, below, path)
}

// ToolNameBeforeTransforms returns the name, below s's transforms, of the
// tool they serve as name, as a tools/call reaches it: name itself on a
// server without transforms. It returns false for a tool a transform
// serves of its own, such as search_tools, for one the caller may not
// use, and, on a server with transforms, outside a request. An extension
// that keys its settings by tool name looks a name up again by the name
// this returns, so that a setting follows its tool through a rename, as a
// setting on a tool does in Python FastMCP.
func (s *Server) ToolNameBeforeTransforms(ctx context.Context, name string) (string, bool) {
	if len(s.currentTransforms()) == 0 {
		return name, true
	}
	state, ok := ctx.Value(chainKey{}).(*chainState)
	if !ok {
		return "", false
	}
	session, extra := s.lookupSession(ctx, state)
	return s.toolNameBelow(withToolLookups(ctx), session, extra, name)
}
