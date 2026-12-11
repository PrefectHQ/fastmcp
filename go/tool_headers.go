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
	if !claimHeaderCheck(ctx) {
		return nil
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
//
// The headers are checked once, by the first layer that finds the tool
// the call reaches (see claimHeaderCheck): that is the tool the client
// called, as the server's transforms serve it, with the arguments the
// client sent, and a server mounted below it, or a transform below that
// renamed the tool's arguments, does not check them again against its
// own form of the tool.
type sentCall struct {
	// server is the server the client sent the call to.
	server  *Server
	req     *mcp.CallToolRequest
	routed  atomic.Bool
	checked atomic.Bool
	// inProcess is set when a handler made the call with [CallTool].
	inProcess bool
}

type sentKey struct{}

// withSentCall returns ctx carrying a copy of req, which the client sent
// s, when req is a tools/call.
func withSentCall(ctx context.Context, s *Server, req mcp.Request) context.Context {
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
	return context.WithValue(ctx, sentKey{}, &sentCall{server: s, req: &sent})
}

// claimHeaderCheck reports whether the caller is the first to check the
// Mcp-Param-* headers of the call in ctx, and records that they are
// checked. A call that ctx carries no sentCall for is checked wherever it
// is asked.
func claimHeaderCheck(ctx context.Context) bool {
	sent, ok := ctx.Value(sentKey{}).(*sentCall)
	return !ok || sent.checked.CompareAndSwap(false, true)
}

// withInProcessCall returns ctx for req, a request a handler makes of its
// own server, with a sentCall of its own: the client sent neither its
// arguments nor the HTTP headers it carries from the handler's request, so
// its headers are not checked, and it does not mark the client's call
// routed or checked.
func withInProcessCall(ctx context.Context, s *Server, req mcp.Request) context.Context {
	call, isCall := req.(*mcp.CallToolRequest)
	if !isCall {
		return ctx
	}
	sent := &sentCall{server: s, req: call, inProcess: true}
	sent.checked.Store(true)
	return context.WithValue(ctx, sentKey{}, sent)
}

// CalledInProcess reports whether the tools/call that ctx belongs to is one
// a handler made of its own server with [CallTool], such as a search
// transform's call_tool, rather than one a client sent. It is for a
// [Extension.InterceptToolCall] that acts only on the client's own call, as the
// tasks extension does: a call in process returns its result to the
// handler that made it, so it cannot become a task.
func CalledInProcess(ctx context.Context) bool {
	sent, ok := ctx.Value(sentKey{}).(*sentCall)
	return ok && sent.inProcess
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

// calledTool returns the tool that req, a tools/call, would reach, as the
// client lists it, and false when the caller may not use it: through the
// server's transforms, or else in its own registry or its providers.
func (s *Server) calledTool(ctx context.Context, req *mcp.CallToolRequest) (*mcp.Tool, bool) {
	name := req.Params.Name
	if len(s.currentTransforms()) > 0 {
		return s.transformedTool(ctx, s.sessionOr(req.Session), req.Extra, name)
	}
	// The call reaches the tool that the routing screens it to: none for
	// a tool the caller may not see, or the twin that stands in for a
	// disabled one.
	twin, twinTool, refused := s.screenTool(ctx, req.Session, req.Extra, name)
	switch {
	case refused:
		return nil, false
	case twin != nil:
		return twinTool, true
	}
	tool := s.reachedTool(ctx, req.Session, req.Extra, name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, bound := s.boundTools[name]; bound && b.registered == tool {
		return b.listed, true
	}
	return tool, true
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
	return s.checkSentCall(ctx, sent.req)
}

// CheckToolCallHeaders checks the Mcp-Param-* headers of the tools/call in
// ctx, as the client sent it, against the tool the call reaches, as the
// server checks them before the tool runs: a mismatch is a HeaderMismatch
// (-32020) *jsonrpc.Error, which the server answers with HTTP status 400.
// A tool the caller may not see is not checked, so the answer does not
// show that it exists, and a context that holds no tools/call has nothing
// to check. An extension that answers a call in place of the tool, as the
// tasks extension does when it creates a task, checks first, so that a
// call the server refuses leaves nothing behind.
func CheckToolCallHeaders(ctx context.Context) error {
	sent, ok := ctx.Value(sentKey{}).(*sentCall)
	if !ok {
		return nil
	}
	if sent.checked.Load() {
		// The routing checked the call already, or it is a call a handler
		// made in-process, which the client sent no headers for.
		return nil
	}
	return sent.server.checkSentCall(ctx, sent.req)
}

// checkSentCall checks the headers of req, a tools/call the client sent
// s, against the tool it reaches, when the caller may see it.
func (s *Server) checkSentCall(ctx context.Context, req *mcp.CallToolRequest) error {
	tool, found := s.calledTool(ctx, req)
	if !found || s.middlewareDenies(ctx, tool) {
		return nil
	}
	if err := checkParamHeaders(req, tool); err != nil {
		return refuseWithStatus(ctx, http.StatusBadRequest, err)
	}
	return nil
}
