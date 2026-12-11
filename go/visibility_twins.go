package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A request that reaches a disabled component may be answered by its
// twin: a mounted server's component with the same key, kind, name or
// URI, and version, that is not disabled, as Python FastMCP's _shown_twin
// lets it. The lists show that twin in place of the disabled component,
// so the requests answer what the lists show. Only a mounted server's
// component stands in, because it runs through that server's own routing
// and checks; a plain provider's would run past them. A component hidden
// by its auth checks has no twin.

// shownTwin returns the first mounted server among s's providers that
// find, given the provider and its index, finds a component with the key
// of disabled in, and that component, when it is not disabled for the
// request in ctx.
func shownTwin[T any](ctx context.Context, s *Server, disabled componentView, find func(int, Provider) (T, bool)) (Provider, T, bool) {
	var zero T
	for i, p := range s.currentProviders() {
		if len(servedServers(p)) == 0 {
			continue
		}
		item, found := find(i, p)
		if !found {
			continue
		}
		v := viewOf(any(item))
		if v.kind == disabled.kind && v.address == disabled.address && v.version == disabled.version && !s.disabled(ctx, any(item)) {
			return p, item, true
		}
	}
	return nil, zero, false
}

// reachedTool returns the tool that a tools/call of name reaches: the
// SDK's, which holds the server's own, then the first provider's that
// lists the name. A tool that no one lists is judged by its name alone.
func (s *Server) reachedTool(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) *mcp.Tool {
	if tool, found := s.sdkTool(ctx, session, extra, name); found {
		return tool
	}
	for i, p := range s.currentProviders() {
		if tool, found := s.providerTool(ctx, i, p, name); found {
			return tool
		}
	}
	return &mcp.Tool{Name: name}
}

// screenTool applies the visibility that the routing applies to a
// tools/call of name before it looks for the tool: refused reports a tool
// the caller may not see, which the routing answers as unknown, and twin
// is the mounted server that serves the tool standing in for a disabled
// one, with that tool. [Server.callTool] routes by it, and the walk of
// [ToolProvider] follows it, so the two agree on the tool a call reaches.
func (s *Server) screenTool(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) (twin Provider, twinTool *mcp.Tool, refused bool) {
	if s.hidden(ctx, "tool", name) {
		return nil, nil, true
	}
	if !s.filtersComponents(ctx) {
		return nil, nil, false
	}
	reached := s.reachedTool(ctx, session, extra, name)
	if !disabledItem(ctx, s, reached) {
		return nil, nil, false
	}
	twin, twinTool, found := shownTwin(ctx, s, viewOf(reached), func(i int, p Provider) (*mcp.Tool, bool) {
		return s.providerTool(ctx, i, p, name)
	})
	return twin, twinTool, !found
}

// reachedPrompt returns the prompt that a prompts/get of name reaches,
// found as reachedTool finds a tool.
func (s *Server) reachedPrompt(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) *mcp.Prompt {
	byName := func(p *mcp.Prompt) bool { return p != nil && p.Name == name }
	res, _ := s.sdk(ctx, "prompts/list", &mcp.ListPromptsRequest{Session: s.sessionOr(session), Extra: extra, Params: &mcp.ListPromptsParams{}})
	list, _ := res.(*mcp.ListPromptsResult)
	if prompt, found := first(list.Prompts, byName); found {
		return prompt
	}
	for _, p := range s.currentProviders() {
		prompts, _ := p.ListPrompts(ctx)
		if prompt, found := first(prompts, byName); found {
			return prompt
		}
	}
	return &mcp.Prompt{Name: name}
}

// getTwin gets the twin of the disabled prompt that req reaches, and
// reports whether there was one.
func (s *Server) getTwin(ctx context.Context, req *mcp.GetPromptRequest, disabled *mcp.Prompt) (mcp.Result, bool, error) {
	p, _, found := shownTwin(ctx, s, viewOf(disabled), func(_ int, p Provider) (*mcp.Prompt, bool) {
		prompts, _ := p.ListPrompts(ctx)
		return first(prompts, func(p *mcp.Prompt) bool { return p != nil && p.Name == req.Params.Name })
	})
	if !found {
		return nil, false, nil
	}
	res, _, err := p.GetPrompt(ctx, req)
	return res, true, err
}

// readTwin reads the twin of disabled, the fixed resource that req
// reaches, and reports whether there was one.
func (s *Server) readTwin(ctx context.Context, req *mcp.ReadResourceRequest, disabled *mcp.Resource) (mcp.Result, bool, error) {
	p, _, found := shownTwin(ctx, s, viewOf(disabled), func(_ int, p Provider) (*mcp.Resource, bool) {
		return fixedResource(ctx, p, req.Params.URI)
	})
	if !found {
		return nil, false, nil
	}
	provided, _, err := p.ReadResource(ctx, req)
	res, err := s.completeRead(provided, err, req.Params.URI, "")
	return res, true, err
}

// fixedResource returns the fixed resource p lists at uri.
func fixedResource(ctx context.Context, p Provider, uri string) (*mcp.Resource, bool) {
	resources, _ := p.ListResources(ctx)
	return first(resources, func(r *mcp.Resource) bool { return r != nil && r.URI == uri })
}
