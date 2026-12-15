package fastmcp

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listTransformed returns the merged list for req, a list request, as the
// server's transforms list it: after the server's own auth checks have
// hidden what the caller may not see, as Python FastMCP filters after its
// transforms with checks that the transformed components keep. The list
// keeps the first component of each name or URI, as merge does.
func (s *Server) listTransformed(ctx context.Context, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	ts := s.currentTransforms()
	if len(ts) != 0 {
		ctx = context.WithValue(s.asAlias(ctx, ""), aliasCatalogKey{s}, &sync.Map{})
	}
	switch r := req.(type) {
	case *mcp.ListToolsRequest:
		res, err := toolLister.list(ctx, s, r, s.listBoundTools(next))
		if err != nil || len(ts) == 0 {
			return res, err
		}
		list, _ := res.(*mcp.ListToolsResult)
		base := slices.Clone(list.Tools)
		if _, err := transformedList(ctx, s, ts, toolLister, Transform.ListTools)(list, nil); err != nil {
			return nil, err
		}
		list.Tools = s.withoutDenied(ctx, ts, base, list.Tools)
		return list, nil
	case *mcp.ListResourcesRequest:
		return transformedList(ctx, s, ts, resourceLister, Transform.ListResources)(resourceLister.list(ctx, s, r, next))
	case *mcp.ListResourceTemplatesRequest:
		return transformedList(ctx, s, ts, templateLister, Transform.ListResourceTemplates)(
			templateLister.list(ctx, s, r, s.advertiseTemplates(next)))
	}
	r, _ := req.(*mcp.ListPromptsRequest)
	return transformedList(ctx, s, ts, promptLister, Transform.ListPrompts)(promptLister.list(ctx, s, r, next))
}

// transformedList returns a function that passes the items of a list
// result through ts.
func transformedList[P mcp.Params, R mcp.Result, T any](ctx context.Context, s *Server, ts []Transform, l lister[P, R, T],
	list func(Transform, context.Context, []T) ([]T, error),
) func(mcp.Result, error) (mcp.Result, error) {
	return func(res mcp.Result, err error) (mcp.Result, error) {
		if err != nil || len(ts) == 0 {
			return res, err
		}
		typed, _ := res.(R)
		items, err := projectAliases(ctx, s, ts, *l.items(typed), l.key, list)
		if err != nil {
			return nil, err
		}
		items = slices.DeleteFunc(items, func(item T) bool { return s.hiddenAsServed(ctx, item) })
		*l.items(typed) = merge([][]T{items}, l.key)
		return typed, nil
	}
}

// callTransformed returns call, the server's own tools/call routing, as
// the server's transforms serve it: a name goes through each transform,
// last added first, to the tool the server serves.
func (s *Server) callTransformed(call ToolCallHandler) ToolCallHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		ts := s.currentTransforms()
		ctx = s.asAlias(ctx, req.Params.Name)
		if len(ts) == 0 {
			return call(ctx, req)
		}
		tool, ok := toolChain(ts, s.ownTools(req.Session, req.Extra, call))(ctx, req.Params.Name)
		if !ok || tool.Call == nil || tool.denied(ctx) || tool.Definition != nil && s.hiddenAsServed(ctx, tool.Definition) {
			return nil, unknownComponent("tool", req.Params.Name)
		}
		// The client chose the Mcp-Param-* headers by the tool it called,
		// so they are checked against that tool, with the arguments it
		// sent, and not again below, where a transform may have renamed
		// the tool's arguments.
		if tool.Definition != nil && claimHeaderCheck(ctx) {
			if err := checkParamHeaders(sentRequest(ctx, req), tool.Definition); err != nil {
				return nil, refuseWithStatus(ctx, http.StatusBadRequest, err)
			}
		}
		res, err := tool.Call(ctx, req)
		// The routing below the transforms refuses a tool hidden under
		// its name there, which the client did not call, so the refusal
		// names the tool the client called.
		if rpcErr, isRPC := err.(*jsonrpc.Error); isRPC && rpcErr.Code == jsonrpc.CodeInvalidParams && strings.HasPrefix(rpcErr.Message, "unknown tool ") { //nolint:errorlint // only the routing's own refusal is unwrapped
			return nil, unknownComponent("tool", req.Params.Name)
		}
		// A masked error names the tool the client called, as Python's
		// does, not the name a transform renamed it from.
		if f, isFailure := err.(*failure); isFailure && f.call.Method == "tools/call" && f.call.Name != req.Params.Name { //nolint:errorlint // only an unwrapped failure is the call's own
			renamed := *f
			renamed.call.Name = req.Params.Name
			return res, &renamed
		}
		return res, err
	}
}

// withoutDenied returns listed, the tools as ts list them, without those
// that the server's auth checks deny as transformed, as Python filters a
// list after its transforms. base is the list before ts, by which a tool
// is found again through ts.
func (s *Server) withoutDenied(ctx context.Context, ts []Transform, base, listed []*mcp.Tool) []*mcp.Tool {
	if !s.hasChecks("tool") {
		return listed
	}
	get := toolChain(ts, func(_ context.Context, name string) (Tool, bool) {
		def, ok := first(base, func(t *mcp.Tool) bool { return t.Name == name })
		return Tool{Definition: def, checks: s.ownChecks("tool", name)}, ok
	})
	return slices.DeleteFunc(listed, func(t *mcp.Tool) bool {
		tool, ok := get(ctx, t.Name)
		tool.Definition = t
		return ok && tool.denied(ctx)
	})
}

// ownTools returns the lookup of the server's tools before its
// transforms: each answers a call with call, and its definition is what
// ownTool finds.
func (s *Server) ownTools(session *mcp.ServerSession, extra *mcp.RequestExtra, call ToolCallHandler) GetToolFunc {
	return func(ctx context.Context, name string) (Tool, bool) {
		def, _ := s.ownTool(ctx, session, extra, name)
		return Tool{Definition: def, Call: call, checks: s.ownChecks("tool", name)}, true
	}
}

// ownTool finds the tool by name as the server's routing resolves it,
// before its transforms: none that the caller may not see, the twin that
// stands in for a disabled one, else in its own registry, then in its
// providers in order. It
// runs no middleware, neither the server's nor that of servers mounted on
// it, which are asked the same way, so finding a tool shows no middleware
// a tools/list the client never sent. session is a session of the
// server's SDK server, and extra the caller's transport details.
func (s *Server) ownTool(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) (*mcp.Tool, bool) {
	// The routing screens the call first, as screenTool describes.
	twin, twinTool, refused := s.screenTool(ctx, session, extra, name)
	switch {
	case refused:
		return nil, false
	case twin != nil:
		return twinTool, true
	}
	if tool, found := cachedTool(ctx, boundListKey{s, session}, name, func() []*mcp.Tool {
		req := &mcp.ListToolsRequest{Session: session, Extra: extra, Params: &mcp.ListToolsParams{}}
		// The SDK lists its registry whole, in one page, and fails only
		// for a bad cursor, which this request does not send.
		res, _ := s.listBoundTools(s.sdk)(ctx, "tools/list", req)
		return listedItems(toolLister, res)
	}); found {
		return tool, true
	}
	for i, p := range s.currentProviders() {
		if tool, found := s.providerTool(ctx, i, p, name); found {
			return tool, true
		}
	}
	return nil, false
}

// transformedTool finds the tool by name as a tools/call reaches it,
// through the server's transforms, without running middleware.
func (s *Server) transformedTool(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) (*mcp.Tool, bool) {
	ts := s.currentTransforms()
	ctx = s.asAlias(ctx, name)
	if len(ts) == 0 {
		tool, ok := s.ownTool(ctx, session, extra, name)
		return tool, ok && (!s.filtersComponents(ctx) || !disabledItem(ctx, s, tool))
	}
	// A lookup calls nothing, so the tools it finds have no handler.
	tool, ok := toolChain(ts, s.ownTools(session, extra, nil))(ctx, name)
	return tool.Definition, ok && tool.Definition != nil && !tool.denied(ctx) && !s.hiddenAsServed(ctx, tool.Definition)
}

// readTransformed reads req's resource through the server's transforms,
// down to read, the server's own routing of resources/read.
func (s *Server) readTransformed(ctx context.Context, req *mcp.ReadResourceRequest, next mcp.MethodHandler,
	read func(context.Context, *mcp.ReadResourceRequest) (mcp.Result, error),
) (mcp.Result, error) {
	ts := s.currentTransforms()
	ctx = s.asAlias(ctx, req.Params.URI)
	if len(ts) == 0 {
		return read(ctx, req)
	}
	hidden := s.servedResourceCheck(ctx, ts, req, next, s.currentProviders())
	if hidden(req.Params.URI) {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	res, served, err := readChain(ts, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
		res, err := read(ctx, req)
		if sdkRefused(err, "Resource not found") {
			return nil, false, nil
		}
		typed, _ := res.(*mcp.ReadResourceResult)
		return typed, true, err
	})(ctx, req)
	if !served {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	return orNilResult(res, err)
}

// getTransformed renders req's prompt through the server's transforms,
// down to get, the server's own routing of prompts/get.
func (s *Server) getTransformed(ctx context.Context, req *mcp.GetPromptRequest, next mcp.MethodHandler,
	get func(context.Context, *mcp.GetPromptRequest) (mcp.Result, error),
) (mcp.Result, error) {
	ts := s.currentTransforms()
	ctx = s.asAlias(ctx, req.Params.Name)
	if len(ts) == 0 {
		return get(ctx, req)
	}
	if s.servedPromptHidden(ctx, ts, req, next) {
		return nil, unknownComponent("prompt", req.Params.Name)
	}
	res, served, err := promptChain(ts, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
		res, err := get(ctx, req)
		if sdkRefused(err, fmt.Sprintf("unknown prompt %q", req.Params.Name)) {
			return nil, false, nil
		}
		typed, _ := res.(*mcp.GetPromptResult)
		return typed, true, err
	})(ctx, req)
	if !served {
		return nil, unknownComponent("prompt", req.Params.Name)
	}
	return orNilResult(res, err)
}

// orNilResult returns res as an [mcp.Result], or nil with err, so that a
// failed read or get does not return a typed nil pointer in place of no
// result.
func orNilResult[R mcp.Result](res R, err error) (mcp.Result, error) {
	if err != nil {
		return nil, err
	}
	return res, nil
}
