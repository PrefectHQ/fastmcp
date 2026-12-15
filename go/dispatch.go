package fastmcp

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PrefectHQ/fastmcp/go/internal/responsecache"
)

// sdkPageSize is the page size the SDK server is built with. The
// dispatcher pages every list itself, after merging in the providers'
// components, so it asks the SDK for everything in one page. It fits in a
// 32-bit int, because the SDK adds one to it.
const sdkPageSize = 1 << 30

// listChangedSentinel is the name of the component that list-changed
// notifications add and remove to make the SDK notify its listeners. No
// list shows it.
const listChangedSentinel = "fastmcp.list-changed"

// A dispatchWrapper is one layer of the middleware chain around the
// dispatcher's routing.
type dispatchWrapper func(next mcp.MethodHandler) mcp.MethodHandler

// dispatch is the one receiving middleware the server installs in the SDK,
// inside the count of running handlers. It puts the request in the
// context, runs the middleware chain, and then routes the request: the
// list methods merge in the providers, tools/call runs the extensions'
// interceptors, and calls, reads, and gets go to the providers when the
// server serves nothing by their name or URI.
//
// Python FastMCP runs middleware first-added-first, and go-sdk runs
// whatever AddReceivingMiddleware added last first, so the server keeps
// its own ordered chain here instead of adding each layer to the SDK.
//
// The tools/list answer the client gets carries the fields that the
// server's ToolAdvertiser extensions add; see advertiseTools.
//
// What the chain returns goes through atBoundary, which turns a panic
// into an error and an error into what Python FastMCP sends for it, with
// or without middleware.
//
// A list request goes through the chain without its cursor, and the chain
// returns the whole merged list, which dispatch pages afterward, as Python
// FastMCP does. A middleware layer that filters a list or adds to it then
// works on every component, not on one page.
func (s *Server) dispatch(next mcp.MethodHandler) mcp.MethodHandler {
	// The SDK's own handler serves whichever server the request's session
	// belongs to, so mounting this server routes through it with a session
	// of this server (see mountedServer).
	s.sdk = next
	route := func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return s.route(ctx, method, req, next)
	}
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		req = s.restoreScreenedName(ctx, req)
		ctx = withSentCall(ctx, s, req)
		ctx = withRequest(ctx, &request{server: s, src: newLiveSource(method, req), rules: newCallerRulesCache()})
		paged, req, cursor := pagerOf(req)
		return s.atBoundary(method, req, func() (mcp.Result, error) {
			return s.traced(ctx, method, req, func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				res, err := s.serveChain(ctx, method, req, route)
				if err == nil {
					if checkErr := s.checkUnroutedCall(ctx); checkErr != nil {
						return nil, checkErr
					}
				}
				if err != nil || paged == nil {
					return res, err
				}
				res, err = paged.page(res, cursor, s.pageSize())
				if err != nil {
					return nil, err
				}
				return s.advertiseTools(ctx, req, route, res), nil
			})
		})
	}
}

// addMiddleware appends a layer to the middleware chain. The first layer
// added runs first.
func (s *Server) addMiddleware(wrap dispatchWrapper) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.middleware = append(s.middleware, wrap)
}

// route sends one request to where it is handled.
func (s *Server) route(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	switch r := req.(type) {
	case *mcp.ListToolsRequest, *mcp.ListResourcesRequest, *mcp.ListResourceTemplatesRequest, *mcp.ListPromptsRequest:
		return s.listTransformed(ctx, req, next)
	case *mcp.CallToolRequest:
		return s.interceptToolCall(s.callTool(next))(ctx, r)
	case *mcp.ReadResourceRequest:
		return s.readTransformed(ctx, r, next, func(ctx context.Context, r *mcp.ReadResourceRequest) (mcp.Result, error) {
			return s.readResource(ctx, r, next)
		})
	case *mcp.GetPromptRequest:
		return s.getTransformed(ctx, r, next, func(ctx context.Context, r *mcp.GetPromptRequest) (mcp.Result, error) {
			return s.getPrompt(ctx, r, next)
		})
	case *mcp.CompleteRequest:
		return s.complete(ctx, r, next)
	case *mcp.SubscriptionsListenRequest:
		return s.listen(ctx, r, next)
	}
	return next(ctx, method, req)
}

// callTool returns the end of the tools/call chain: the server's
// transforms (callTransformed), and below them its own tools. The SDK's registry
// comes first: it holds the server's own tools and any added directly
// through [Server.MCP], and the tools list puts them first too. A name the
// SDK does not know goes to the first provider that serves it, and a name
// nobody serves gets the SDK's "unknown tool" error. Before a provider
// that lists the tool is called, the call is checked against the tool as
// the SDK checks its own (checkProviderCall).
//
// A call on a context from [Detach], which an extension makes after the
// request has ended or in place of it, has no boundary after it to turn
// an error into what the client sees, so callTool does that itself.
func (s *Server) callTool(next mcp.MethodHandler) ToolCallHandler {
	call := func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		markRouted(ctx)
		ctx = withToolLookups(ctx)
		twin, twinTool, refused := s.screenTool(ctx, req.Session, req.Extra, req.Params.Name)
		switch {
		case refused:
			return nil, unknownComponent("tool", req.Params.Name)
		case twin != nil:
			if err := s.checkProviderCall(ctx, req, twinTool); err != nil {
				return nil, err
			}
			res, _, err := twin.CallTool(ctx, req)
			return res, err
		}
		if err := s.checkOwnHeaders(ctx, req); err != nil {
			return nil, err
		}
		res, err := next(ctx, "tools/call", req)
		if !sdkRefused(err, fmt.Sprintf("unknown tool %q", req.Params.Name)) {
			return res, err
		}
		for i, p := range s.currentProviders() {
			if tool, listed := s.providerTool(ctx, i, p, req.Params.Name); listed {
				if checkErr := s.checkProviderCall(ctx, req, tool); checkErr != nil {
					return nil, checkErr
				}
			}
			if provided, ok, providedErr := p.CallTool(ctx, req); ok {
				return provided, providedErr
			}
		}
		return nil, err
	}
	transformed := s.callTransformed(call)
	return func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		res, err := transformed(ctx, req)
		if r, ok := requestFrom(ctx); ok && err != nil {
			if _, detached := r.src.(detachedSource); detached {
				return s.chainError(req, err)
			}
		}
		return res, err
	}
}

// readResource reads from the server's own fixed resource at the URI, then
// its templates in registration order, then the SDK's registry, which
// holds resources and templates added directly through [Server.MCP], and
// last the providers in order. A URI nobody serves gets the SDK's
// "resource not found" error. The server's own components that the caller
// may not see are skipped, as [Server.ownRead] describes.
//
// The SDK's own template matcher is not used for the server's templates,
// because it tries templates in sorted order, stops at the first it
// matches, and refuses a {name} value with a query, a fragment, or a
// character outside RFC 3986's unreserved set.
//
// The SDK refuses a resources/read without params before any middleware
// runs, so req.Params is set here, as it is for tools/call and prompts/get.
func (s *Server) readResource(ctx context.Context, req *mcp.ReadResourceRequest, next mcp.MethodHandler) (mcp.Result, error) {
	uri := req.Params.URI
	own := s.ownRead(ctx, uri)
	if own.fixed {
		return next(ctx, "resources/read", req)
	}
	for _, route := range own.routes {
		if res, matched, err := route.read(ctx, req); matched {
			return s.completeRead(res, err, uri, route.mimeType)
		}
	}
	disabled, refused := own.twin, own.refused
	if !refused {
		disabled, refused = s.sdkReadDisabled(ctx, uri)
	}
	if refused {
		if res, found, err := s.readTwin(ctx, req, disabled); found {
			return s.completeRead(res, err, uri, "")
		}
		return nil, mcp.ResourceNotFoundError(uri)
	}
	res, err := next(ctx, "resources/read", req)
	if !sdkRefused(err, "Resource not found") {
		return res, err
	}
	lookup := templateReadContext(ctx, req)
	for _, p := range s.currentProviders() {
		if disabled, off := s.providerReadDisabled(lookup, p, uri); off {
			if res, found, twinErr := s.readTwin(ctx, req, disabled); found {
				return s.completeRead(res, twinErr, uri, "")
			}
			return nil, err
		}
		if provided, ok, providedErr := p.ReadResource(ctx, req); ok {
			return s.completeRead(provided, providedErr, uri, "")
		}
	}
	return nil, err
}

// getPrompt renders the prompt from the SDK's registry, which holds the
// server's own prompts and any added directly through [Server.MCP], and
// otherwise from the first provider that serves it. A name nobody serves
// gets the SDK's "unknown prompt" error.
func (s *Server) getPrompt(ctx context.Context, req *mcp.GetPromptRequest, next mcp.MethodHandler) (mcp.Result, error) {
	if s.hidden(ctx, "prompt", req.Params.Name) {
		return nil, unknownComponent("prompt", req.Params.Name)
	}
	if s.filtersComponents(ctx) {
		if reached := s.reachedPrompt(ctx, req.Session, req.Extra, req.Params.Name); disabledItem(ctx, s, reached) {
			if res, twin, err := s.getTwin(ctx, req, reached); twin {
				return res, err
			}
			return nil, unknownComponent("prompt", req.Params.Name)
		}
	}
	res, err := next(ctx, "prompts/get", req)
	if !sdkRefused(err, fmt.Sprintf("unknown prompt %q", req.Params.Name)) {
		return res, err
	}
	for _, p := range s.currentProviders() {
		if provided, ok, providedErr := p.GetPrompt(ctx, req); ok {
			return provided, providedErr
		}
	}
	return nil, err
}

// sdkRefused reports whether err is the error the SDK returns for a name
// or URI its registry does not hold: invalid params, with message. The SDK has no lookup method, so
// asking it to serve the request and matching its refusal is the only way
// to know. When an SDK upgrade changes one of these errors, no provider is
// reached, and TestCallsGoToTheServerThenTheFirstProvider fails.
func sdkRefused(err error, message string) bool {
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	return ok && rpcErr.Code == jsonrpc.CodeInvalidParams && rpcErr.Message == message
}

// A lister merges one list method's SDK result with the providers' lists,
// and pages the list the middleware chain returns.
type lister[P mcp.Params, R mcp.Result, T any] struct {
	method string
	// stripCursor returns a copy of params without its cursor, which the
	// SDK cannot read, and the cursor.
	stripCursor func(P) (P, string)
	// items and nextCursor point into a result.
	items      func(R) *[]T
	nextCursor func(R) *string
	clone      func(R) R
	key        func(T) string
	provided   func(context.Context, Provider) ([]T, error)
}

// list returns the SDK's list merged with every provider's, whole.
func (l lister[P, R, T]) list(ctx context.Context, s *Server, req *mcp.ServerRequest[P], next mcp.MethodHandler) (mcp.Result, error) {
	return l.listFrom(ctx, s, req, next, s.currentProviders())
}

// listFrom lets skill visibility checks reuse the same provider lists
// before and after applying the server's transforms.
func (l lister[P, R, T]) listFrom(ctx context.Context, s *Server, req *mcp.ServerRequest[P], next mcp.MethodHandler, providers []Provider) (mcp.Result, error) {
	res, err := next(ctx, l.method, req)
	if err != nil {
		return nil, err
	}
	list, _ := res.(R)
	lists := [][]T{*l.items(list)}
	for _, p := range providers {
		items, listErr := mountedAliasesFor(ctx, s, p, l.provided)
		if listErr != nil {
			responsecache.PreventStorage(ctx)
			// Python FastMCP's default: one failing provider does not take
			// the whole list down.
			s.logger().Warn("fastmcp: a provider failed to list its components; leaving them out", "method", l.method, "error", listErr)
			continue
		}
		lists = append(lists, items)
	}
	if s.filtersComponents(ctx) {
		// A disabled component leaves its key to the next list's, which
		// is the twin that answers for it (see shownTwin).
		for i, items := range lists {
			lists[i] = slices.DeleteFunc(slices.Clone(items), func(item T) bool { return disabledItem(ctx, s, item) })
		}
	}
	*l.items(list) = withoutHidden(ctx, s, l.method, merge(lists, l.key), l.key)
	return list, nil
}

// A pager pages the list that the middleware chain returns for one list
// method.
type pager interface {
	page(res mcp.Result, cursor string, size int) (mcp.Result, error)
}

// pagerOf returns the pager for req's list method, a copy of req without
// its cursor, and the cursor. When req is not a list request, it returns a
// nil pager and req itself.
func pagerOf(req mcp.Request) (pager, mcp.Request, string) {
	switch r := req.(type) {
	case *mcp.ListToolsRequest:
		return toolLister.withoutCursor(r)
	case *mcp.ListResourcesRequest:
		return resourceLister.withoutCursor(r)
	case *mcp.ListResourceTemplatesRequest:
		return templateLister.withoutCursor(r)
	case *mcp.ListPromptsRequest:
		return promptLister.withoutCursor(r)
	}
	return nil, req, ""
}

func (l lister[P, R, T]) withoutCursor(req *mcp.ServerRequest[P]) (pager, mcp.Request, string) {
	r := *req
	var cursor string
	r.Params, cursor = l.stripCursor(req.Params)
	return l, &r, cursor
}

// page returns a copy of the list in res, sorted by key, since a
// middleware layer may have added to it out of order, and cut to the page
// after cursor. It copies the result and its items because a middleware
// layer may return the same list to every request, as a cache does. A
// result of another type, which a middleware layer returned in place of
// the list, goes out as it is.
func (l lister[P, R, T]) page(res mcp.Result, cursor string, size int) (mcp.Result, error) {
	list, ok := res.(R)
	if !ok {
		return res, nil
	}
	// A nil list from a typed hook is refused in the chain; this one came
	// from OnMessage, OnRequest, or the routing.
	if isNilResult(list) {
		return nil, noResult(l.method)
	}
	items := slices.Clone(*l.items(list))
	slices.SortStableFunc(items, func(a, b T) int { return cmp.Compare(l.key(a), l.key(b)) })
	page, after, err := pageOf(items, l.key, cursor, size)
	if err != nil {
		return nil, err
	}
	if page == nil {
		// A list result needs an array, not null.
		page = []T{}
	}
	out := l.clone(list)
	*l.items(out), *l.nextCursor(out) = page, after
	return out, nil
}

// shallowCopy returns a copy of *r that shares its fields' values.
func shallowCopy[S any](r *S) *S {
	c := *r
	return &c
}

// merge returns the items of every list, keeping the first item of each
// key and leaving out the list-changed sentinel, sorted by key. It never
// returns nil, because a list result needs an array, not null.
func merge[T any](lists [][]T, key func(T) string) []T {
	seen := map[string]bool{listChangedSentinel: true}
	out := []T{}
	for _, list := range lists {
		for _, item := range list {
			if k := key(item); !seen[k] {
				seen[k] = true
				out = append(out, item)
			}
		}
	}
	slices.SortFunc(out, func(a, b T) int { return cmp.Compare(key(a), key(b)) })
	return out
}

// pageOf returns the page of sorted items that follows cursor, at most
// size of them, and the cursor of the next page, or "" when this page is
// the last. The cursor is the last key of the previous page, JSON-encoded
// so that an empty key still makes a cursor that is not empty, and then
// base64-encoded so that clients treat it as opaque. Paging by key, not by
// position, means an item added between two pages does not shift the next
// page.
func pageOf[T any](items []T, key func(T) string, cursor string, size int) ([]T, string, error) {
	start := 0
	if cursor != "" {
		var after string
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err == nil {
			err = json.Unmarshal(raw, &after)
		}
		if err != nil {
			return nil, "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid cursor"}
		}
		start, _ = slices.BinarySearchFunc(items, after, func(item T, k string) int {
			// Items equal to after sort before it, so the search lands on
			// the first item past it.
			return cmp.Or(cmp.Compare(key(item), k), -1)
		})
	}
	items = items[start:]
	if len(items) <= size {
		return items, "", nil
	}
	last, _ := json.Marshal(key(items[size-1]))
	return items[:size], base64.RawURLEncoding.EncodeToString(last), nil
}

// pageSize returns the most items one page of a list holds.
func (s *Server) pageSize() int { return cmp.Or(s.cfg.pageSize, mcp.DefaultPageSize) }

var toolLister = lister[*mcp.ListToolsParams, *mcp.ListToolsResult, *mcp.Tool]{
	method: "tools/list",
	stripCursor: func(p *mcp.ListToolsParams) (*mcp.ListToolsParams, string) {
		c := mcp.ListToolsParams{}
		if p != nil {
			c = *p
		}
		cursor := c.Cursor
		c.Cursor = ""
		return &c, cursor
	},
	clone:      shallowCopy[mcp.ListToolsResult],
	items:      func(r *mcp.ListToolsResult) *[]*mcp.Tool { return &r.Tools },
	nextCursor: func(r *mcp.ListToolsResult) *string { return &r.NextCursor },
	key:        func(t *mcp.Tool) string { return t.Name },
	provided:   func(ctx context.Context, p Provider) ([]*mcp.Tool, error) { return p.ListTools(ctx) },
}

var resourceLister = lister[*mcp.ListResourcesParams, *mcp.ListResourcesResult, *mcp.Resource]{
	method: "resources/list",
	stripCursor: func(p *mcp.ListResourcesParams) (*mcp.ListResourcesParams, string) {
		c := mcp.ListResourcesParams{}
		if p != nil {
			c = *p
		}
		cursor := c.Cursor
		c.Cursor = ""
		return &c, cursor
	},
	clone:      shallowCopy[mcp.ListResourcesResult],
	items:      func(r *mcp.ListResourcesResult) *[]*mcp.Resource { return &r.Resources },
	nextCursor: func(r *mcp.ListResourcesResult) *string { return &r.NextCursor },
	key:        func(r *mcp.Resource) string { return r.URI },
	provided:   func(ctx context.Context, p Provider) ([]*mcp.Resource, error) { return p.ListResources(ctx) },
}

var templateLister = lister[*mcp.ListResourceTemplatesParams, *mcp.ListResourceTemplatesResult, *mcp.ResourceTemplate]{
	method: "resources/templates/list",
	stripCursor: func(p *mcp.ListResourceTemplatesParams) (*mcp.ListResourceTemplatesParams, string) {
		c := mcp.ListResourceTemplatesParams{}
		if p != nil {
			c = *p
		}
		cursor := c.Cursor
		c.Cursor = ""
		return &c, cursor
	},
	clone:      shallowCopy[mcp.ListResourceTemplatesResult],
	items:      func(r *mcp.ListResourceTemplatesResult) *[]*mcp.ResourceTemplate { return &r.ResourceTemplates },
	nextCursor: func(r *mcp.ListResourceTemplatesResult) *string { return &r.NextCursor },
	key:        func(t *mcp.ResourceTemplate) string { return t.URITemplate },
	provided: func(ctx context.Context, p Provider) ([]*mcp.ResourceTemplate, error) {
		return p.ListResourceTemplates(ctx)
	},
}

var promptLister = lister[*mcp.ListPromptsParams, *mcp.ListPromptsResult, *mcp.Prompt]{
	method: "prompts/list",
	stripCursor: func(p *mcp.ListPromptsParams) (*mcp.ListPromptsParams, string) {
		c := mcp.ListPromptsParams{}
		if p != nil {
			c = *p
		}
		cursor := c.Cursor
		c.Cursor = ""
		return &c, cursor
	},
	clone:      shallowCopy[mcp.ListPromptsResult],
	items:      func(r *mcp.ListPromptsResult) *[]*mcp.Prompt { return &r.Prompts },
	nextCursor: func(r *mcp.ListPromptsResult) *string { return &r.NextCursor },
	key:        func(p *mcp.Prompt) string { return p.Name },
	provided:   func(ctx context.Context, p Provider) ([]*mcp.Prompt, error) { return p.ListPrompts(ctx) },
}
