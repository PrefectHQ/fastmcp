package fastmcp

import (
	"cmp"
	"context"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// LookupTool returns the tool a tools/call for name runs, as the server's
// own registry, its providers, and its transforms serve it, before any
// middleware changes the list, and false when the server serves no tool by
// that name. Its _meta holds the tool's tags at fastmcp.tags. A tool that
// a transform leaves out of the list but still serves, as a search
// transform does, is found, because a call reaches it.
//
// The lookups work anywhere a request's ctx reaches: middleware hooks,
// handlers, tools/call interceptors, and custom methods. Outside a request
// they report false. Each one finds the component again without running
// any middleware, which is Python FastMCP's get_tool, get_resource,
// get_resource_template, and get_prompt.
func LookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	list, _, ok := lookupList[*mcp.ListToolsResult](ctx, "tools/list",
		func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
			return &mcp.ListToolsRequest{Session: s, Extra: e, Params: &mcp.ListToolsParams{}}
		})
	if !ok {
		return nil, false
	}
	if tool, found := first(list.Tools, func(t *mcp.Tool) bool { return t.Name == name }); found {
		return tool, true
	}
	// A transform may serve a tool it leaves out of the list, as a search
	// transform does, so a name the list lacks is asked of the transforms.
	state, _ := ctx.Value(chainKey{}).(*chainState)
	session, _ := state.req.GetSession().(*mcp.ServerSession)
	return state.server.transformedTool(context.WithValue(ctx, listingKey{state: state, method: "tools/list"}, true),
		session, state.req.GetExtra(), name)
}

// LookupPrompt returns the prompt a prompts/get for name renders, and
// false when the server serves no prompt by that name. It works where
// [LookupTool] does.
func LookupPrompt(ctx context.Context, name string) (*mcp.Prompt, bool) {
	list, _, ok := lookupList[*mcp.ListPromptsResult](ctx, "prompts/list",
		func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
			return &mcp.ListPromptsRequest{Session: s, Extra: e, Params: &mcp.ListPromptsParams{}}
		})
	if !ok {
		return nil, false
	}
	return first(list.Prompts, func(p *mcp.Prompt) bool { return p.Name == name })
}

// LookupResource returns the fixed resource the server lists at uri, and
// false when it lists none there; a URI that only a template serves is
// [LookupResourceTemplate]'s. It works where [LookupTool] does.
func LookupResource(ctx context.Context, uri string) (*mcp.Resource, bool) {
	list, _, ok := lookupList[*mcp.ListResourcesResult](ctx, "resources/list",
		func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
			return &mcp.ListResourcesRequest{Session: s, Extra: e, Params: &mcp.ListResourcesParams{}}
		})
	if !ok {
		return nil, false
	}
	return first(list.Resources, func(r *mcp.Resource) bool { return r.URI == uri })
}

// LookupResourceTemplate returns the first resource template that matches
// uri, and false when none does. The server's own templates come first,
// in the order they were added, as reads try them; the others follow in
// list order. A template whose form the server cannot parse matches
// nothing. It works where [LookupTool] does.
func LookupResourceTemplate(ctx context.Context, uri string) (*mcp.ResourceTemplate, bool) {
	list, s, ok := lookupList[*mcp.ListResourceTemplatesResult](ctx, "resources/templates/list",
		func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
			return &mcp.ListResourceTemplatesRequest{Session: s, Extra: e, Params: &mcp.ListResourceTemplatesParams{}}
		})
	if !ok {
		return nil, false
	}
	s.mu.Lock()
	own := make([]string, len(s.routes))
	for i, r := range s.routes {
		own[i] = r.authored
	}
	s.mu.Unlock()
	rank := func(t *mcp.ResourceTemplate) int {
		if i := slices.Index(own, t.URITemplate); i >= 0 {
			return i
		}
		return len(own)
	}
	templates := slices.Clone(list.ResourceTemplates)
	slices.SortStableFunc(templates, func(a, b *mcp.ResourceTemplate) int { return cmp.Compare(rank(a), rank(b)) })
	return first(templates, func(t *mcp.ResourceTemplate) bool {
		parsed, err := parseTemplate(t.URITemplate)
		if err != nil {
			return false
		}
		_, matched := parsed.match(uri)
		return matched
	})
}

// lookupList lists one kind of component through the routing of the
// server whose chain ctx is in, past every middleware layer, and returns
// the list and the server.
// The request reuses the session and headers of the request the chain is
// running, so a provider that lists by caller sees the same caller.
func lookupList[R mcp.Result](ctx context.Context, method string,
	build func(*mcp.ServerSession, *mcp.RequestExtra) mcp.Request,
) (R, *Server, bool) {
	var zero R
	state, ok := ctx.Value(chainKey{}).(*chainState)
	if !ok {
		return zero, nil, false
	}
	// A provider that looks up its own kind of component while it lists
	// them would list again without end, so a lookup inside the listing
	// that a lookup of the same kind started finds nothing.
	listing := listingKey{state: state, method: method}
	if ctx.Value(listing) != nil {
		state.server.logger().Error("fastmcp: a lookup ran inside the list it reads, and finds nothing", "method", method)
		return zero, nil, false
	}
	ctx = context.WithValue(ctx, listing, true)
	session, _ := state.req.GetSession().(*mcp.ServerSession)
	res, err := state.terminal(ctx, method, build(session, state.req.GetExtra()))
	list, ok := res.(R)
	return list, state.server, ok && err == nil
}

// listingKey marks a context inside the listing that a lookup of method
// started, in the chain that state describes.
type listingKey struct {
	state  *chainState
	method string
}

// first returns the first item that matches, and false when none does.
func first[T any](items []T, match func(T) bool) (T, bool) {
	i := slices.IndexFunc(items, match)
	if i < 0 {
		var zero T
		return zero, false
	}
	return items[i], true
}
