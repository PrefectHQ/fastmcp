package fastmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// go-sdk checks the Mcp-Param-* headers of a tools/call over HTTP against
// the tool in its registry by that name, before any handler runs. Were the
// server's own tools registered with their header bindings, a tool that
// the caller may not see, because its auth checks deny the caller or it
// is disabled, would answer a header mismatch where an unknown tool
// answers "unknown tool", and tell the caller it exists. So each one is
// registered with the SDK without its bindings, the tools list shows them,
// and the routing checks the headers itself, with go-sdk's rules and
// messages, once it knows the caller may see the tool (see callTool).

// A boundTool is one of the server's own tools whose input schema binds
// headers: the copy registered with the SDK, and the tool as clients
// list it.
type boundTool struct {
	registered, listed *mcp.Tool
}

// registeredTool returns the form of tool to register with the SDK: tool
// itself when its input schema binds no headers, or else a copy without
// the bindings, which it records in s.boundTools. It panics as go-sdk's
// AddTool does when the bindings are not valid.
func (s *Server) registeredTool(tool *mcp.Tool) *mcp.Tool {
	s.unbindTool(tool.Name)
	if len(headerBindings(tool.InputSchema)) == 0 {
		return tool
	}
	// go-sdk validates the bindings only in AddTool, so a throwaway
	// server's AddTool checks them, and panics with the SDK's message.
	mcp.NewServer(&mcp.Implementation{Name: "fastmcp"}, nil).AddTool(tool, nil)
	registered := *tool
	registered.InputSchema = withoutHeaderBindings(tool.InputSchema)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.boundTools[tool.Name] = boundTool{registered: &registered, listed: tool}
	return &registered
}

// unbindTool forgets the bindings recorded for the tool name.
func (s *Server) unbindTool(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.boundTools, name)
}

// withoutHeaderBindings returns schema, an input schema that reads as an
// object, as a JSON object without any x-mcp-header keyword on the
// properties go-sdk reads them from.
func withoutHeaderBindings(schema any) map[string]any {
	raw, _ := json.Marshal(schema)
	var root map[string]any
	_ = json.Unmarshal(raw, &root)
	stripHeaderBindings(root)
	return root
}

func stripHeaderBindings(node map[string]any) {
	props, _ := node["properties"].(map[string]any)
	for _, p := range props {
		prop, ok := p.(map[string]any)
		if !ok {
			continue
		}
		delete(prop, headerKeyword)
		stripHeaderBindings(prop)
	}
}

// listBoundTools returns next, a handler that answers tools/list from the
// SDK's registry, with each of the server's own tools that binds headers
// listed as its author wrote it.
func (s *Server) listBoundTools(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if list, ok := res.(*mcp.ListToolsResult); ok {
			s.mu.Lock()
			defer s.mu.Unlock()
			for i, t := range list.Tools {
				if b, bound := s.boundTools[t.Name]; bound && b.registered == t {
					list.Tools[i] = b.listed
				}
			}
		}
		return res, err
	}
}

// checkOwnHeaders checks the Mcp-Param-* headers of a call that the SDK's
// registry serves, as go-sdk checks them: against the bindings of the
// server's own tool, which the SDK holds without them, or, for a call
// whose name screenParamHeaders took, against the tool added through
// [Server.MCP] that the call now reaches.
func (s *Server) checkOwnHeaders(ctx context.Context, req *mcp.CallToolRequest) error {
	s.mu.Lock()
	b, bound := s.boundTools[req.Params.Name]
	s.mu.Unlock()
	sc, screened := ctx.Value(screenedKey{}).(*screenedCall)
	if !bound && (!screened || sc.server != s || sc.name != req.Params.Name) {
		return nil
	}
	tool, found := s.sdkTool(ctx, req.Session, req.Extra, req.Params.Name)
	switch {
	case !found:
		return nil
	case bound && tool == b.registered:
		tool = b.listed
	}
	if err := checkParamHeaders(sentRequest(ctx, req), tool); err != nil {
		return refuseWithStatus(ctx, http.StatusBadRequest, err)
	}
	return nil
}

// A sentCall is a tools/call as it entered dispatch, before any
// middleware ran, and whether the call reached the routing.
//
// go-sdk checked the Mcp-Param-* headers of its own tools before any
// middleware ran. The routing checks them now, after the middleware, so
// that it checks only a tool the caller may see, but against the
// arguments and headers the client sent: middleware that rewrites the
// arguments does not change the outcome. Middleware that answers a call
// without calling next never reaches the routing, so dispatch checks the
// headers itself afterward (see checkUnroutedCall).
type sentCall struct {
	req    *mcp.CallToolRequest
	routed atomic.Bool
}

type sentKey struct{}

// withSentCall returns ctx carrying a copy of req, when req is a
// tools/call.
func withSentCall(ctx context.Context, req mcp.Request) context.Context {
	call, ok := req.(*mcp.CallToolRequest)
	if !ok || call.Params == nil {
		return ctx
	}
	sent := *call
	params := *call.Params
	params.Arguments = slices.Clone(call.Params.Arguments)
	sent.Params = &params
	if call.Extra != nil {
		extra := *call.Extra
		extra.Header = call.Extra.Header.Clone()
		sent.Extra = &extra
	}
	return context.WithValue(ctx, sentKey{}, &sentCall{req: &sent})
}

// markRouted records that the call in ctx reached the routing, which
// checks its headers.
func markRouted(ctx context.Context) {
	if sent, ok := ctx.Value(sentKey{}).(*sentCall); ok {
		sent.routed.Store(true)
	}
}

// sentRequest returns req with the arguments and headers the client sent,
// when ctx carries them.
func sentRequest(ctx context.Context, req *mcp.CallToolRequest) *mcp.CallToolRequest {
	sent, ok := ctx.Value(sentKey{}).(*sentCall)
	if !ok {
		return req
	}
	checked := *req
	params := *req.Params
	params.Arguments = sent.req.Params.Arguments
	checked.Params = &params
	checked.Extra = sent.req.Extra
	return &checked
}

// checkUnroutedCall checks the headers of a tools/call that middleware
// answered without reaching the routing, against the tool the call would
// have reached, when the caller may see it. A tool the caller may not see
// is not checked, so the answer does not show that it exists.
func (s *Server) checkUnroutedCall(ctx context.Context) error {
	sent, ok := ctx.Value(sentKey{}).(*sentCall)
	if !ok || sent.routed.Load() {
		return nil
	}
	req := sent.req
	name := req.Params.Name
	if s.hidden(ctx, "tool", name) {
		return nil
	}
	tool := s.reachedTool(ctx, req.Session, req.Extra, name)
	if disabledItem(ctx, s, tool) || s.middlewareDenies(ctx, tool) {
		return nil
	}
	s.mu.Lock()
	if b, bound := s.boundTools[name]; bound && b.registered == tool {
		tool = b.listed
	}
	s.mu.Unlock()
	if err := checkParamHeaders(req, tool); err != nil {
		return refuseWithStatus(ctx, http.StatusBadRequest, err)
	}
	return nil
}
