package fastmcp

import (
	"context"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/responsecache"
)

// A Middleware runs around every request and notification the server
// receives, as Python FastMCP's Middleware does. Add one with
// [WithMiddleware] or [Server.AddMiddleware].
//
// Each hook gets the request and next, which runs the rest of the chain:
// the hooks of the middleware added after this one, then the server. A
// hook may change the request before it calls next, change or replace
// what next returns, return an error, or answer without calling next.
//
// For one message, a middleware's hooks run from the most general to the
// most specific: OnMessage, then OnRequest or OnNotification, then the
// hook for the method, such as OnCallTool, whose next runs the next
// middleware's OnMessage. The middleware added first runs first, so it
// sees the request before every other middleware and the result after.
//
// A list hook such as OnListTools sees the whole list, every page of it:
// the server pages a copy of the list the chain returns, so a list hook
// that keeps a result to return again, as a cache does, can return the
// same one each time.
//
// A tool, resource, or prompt that fails or panics is an error to every
// middleware, and [errors.Is] and [errors.As] reach the error its handler
// returned. The server turns it into what the client sees after the
// middleware, and masks it there when the server was built with
// [WithMaskErrorDetails].
//
// Embed [BaseMiddleware] in a middleware's type, to get a default for
// every method and override only the hooks the middleware needs. Later
// versions may add hooks to Middleware, with defaults on BaseMiddleware,
// so a type that embeds it keeps compiling.
type Middleware interface {
	// OnMessage runs for every request and notification. method is the
	// JSON-RPC method, such as "tools/call", and req is the SDK's request
	// value, such as an [*mcp.CallToolRequest].
	OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
	// OnRequest runs for every request, custom methods included, after
	// OnMessage.
	OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
	// OnNotification runs for every notification, after OnMessage. A
	// notification has no result; next returns a nil one.
	OnNotification(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error)
	// OnDiscover runs for server/discover.
	OnDiscover(ctx context.Context, req *DiscoverRequest, next CallNext[*DiscoverRequest, *mcp.DiscoverResult]) (*mcp.DiscoverResult, error)
	// OnCallTool runs for tools/call. Its result is an
	// [*mcp.CallToolResult], or another result type an extension returns
	// in its place, such as a task's.
	OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error)
	// OnReadResource runs for resources/read, after CheckResourceAccess
	// allows the read.
	OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error)
	// OnGetPrompt runs for prompts/get.
	OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error)
	// OnListTools runs for tools/list, with the whole list.
	OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error)
	// OnListResources runs for resources/list, with the whole list.
	OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error)
	// OnListResourceTemplates runs for resources/templates/list, with the
	// whole list.
	OnListResourceTemplates(ctx context.Context, req *mcp.ListResourceTemplatesRequest, next CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error)
	// OnListPrompts runs for prompts/list, with the whole list.
	OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error)
	// OnComplete runs for completion/complete.
	OnComplete(ctx context.Context, req *mcp.CompleteRequest, next CallNext[*mcp.CompleteRequest, *mcp.CompleteResult]) (*mcp.CompleteResult, error)
	// CheckResourceAccess decides whether the caller may read the
	// resource at req's URI, without reading it, and returns an error to
	// refuse. The server calls it before OnReadResource, and wherever else
	// it needs to know whether a read would be allowed, so one policy
	// covers both.
	CheckResourceAccess(ctx context.Context, req *mcp.ReadResourceRequest) error
}

// CallNext runs the rest of the middleware chain for one request: the
// middleware added after the one that holds it, then the server. It is
// Python FastMCP's call_next.
type CallNext[Req, Res any] func(ctx context.Context, req Req) (Res, error)

// A DiscoverRequest is the server/discover request a server receives. The
// SDK's [mcp.DiscoverRequest] is the one a client sends.
type DiscoverRequest = mcp.ServerRequest[*mcp.DiscoverParams]

// WithMiddleware adds middleware to the server in [New], in order, as
// [Server.AddMiddleware] does.
func WithMiddleware(middleware ...Middleware) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) {
			for _, m := range middleware {
				s.AddMiddleware(m)
			}
		})
	}
}

// AddMiddleware adds m to the end of the server's middleware chain, so it
// runs after every middleware added before it. It may be called at any
// time; a request that has started keeps the chain it started with.
// AddMiddleware panics when m is nil.
func (s *Server) AddMiddleware(m Middleware) {
	if m == nil {
		panic("fastmcp: AddMiddleware: the middleware is nil")
	}
	s.mu.Lock()
	s.middleware = append(s.middleware, s.layer(m))
	s.middlewares = append(s.middlewares, m)
	// A request must see the chain and its generation together.
	s.changes.publish(0)
	s.mu.Unlock()
}

// middlewareList returns the middleware values in the order added.
func (s *Server) middlewareList() []Middleware {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.middlewares)
}

// checkResourceAccess asks every middleware, in order, whether the
// caller may read the resource at req's URI, and returns the first
// refusal. It is Python FastMCP's _check_resource_access, for code that
// must know whether a read would be allowed without reading, such as a
// listing of readable files.
func (s *Server) checkResourceAccess(ctx context.Context, req *mcp.ReadResourceRequest) error {
	for _, m := range s.middlewareList() {
		if err := m.CheckResourceAccess(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

// serveChain runs req through s's middleware chain and then terminal.
// dispatch runs it around its routing; mounting a server runs the child's
// chain around the child's routing through it. It puts the chain state in
// ctx, so lookups inside reach terminal past every layer, and a mounted
// child's lookups find the child's components, not its parent's. The
// request's Telemetry wraps terminal, inside the middleware, so its Route
// sees the request as the server routes it; lookups skip it.
func (s *Server) serveChain(ctx context.Context, method string, req mcp.Request, terminal mcp.MethodHandler) (mcp.Result, error) {
	s.mu.Lock()
	chain := slices.Clone(s.middleware)
	generation, bypass := s.generation.Load(), s.sdkExposed || s.hasMounts
	s.mu.Unlock()
	ctx = withChain(ctx, s, terminal, req)
	if err := s.preloadCallerRules(ctx, method); err != nil {
		return nil, err
	}
	if r, ok := requestFrom(ctx); ok && r.rules != nil {
		rules, _ := r.rules.get(s)
		bypass = bypass || len(rules) > 0
	}
	ctx = responsecache.WithScope(ctx, s.cacheID, generation)
	// A parent alias can select a different version for the same child
	// address without changing the client's version selector.
	if bypass || ctx.Value(mountSelectionKey{s}) != nil {
		responsecache.PreventStorage(ctx)
	}
	h := s.routed(ctx, terminal)
	for _, wrap := range slices.Backward(chain) {
		h = wrap(h)
	}
	return h(ctx, method, req)
}

// withChain records in ctx that the request req is in s's middleware
// chain, which ends in terminal.
func withChain(ctx context.Context, s *Server, terminal mcp.MethodHandler, req mcp.Request) context.Context {
	return context.WithValue(ctx, chainKey{}, &chainState{server: s, terminal: terminal, req: req})
}

// layer returns the chain layer that runs m's hooks around next.
func (s *Server) layer(m Middleware) dispatchWrapper {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		typed := typedHooks(m, next)
		onRequest := func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			return m.OnRequest(ctx, method, req, typed)
		}
		onNotification := func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			return m.OnNotification(ctx, method, req, typed)
		}
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if strings.HasPrefix(method, "notifications/") {
				return m.OnMessage(ctx, method, req, onNotification)
			}
			return m.OnMessage(ctx, method, req, onRequest)
		}
	}
}

// typedHooks returns a handler that runs m's hook for the method of req,
// chosen by req's type as the dispatcher's routing chooses, around next.
// A request with no hook of its own goes straight to next.
func typedHooks(m Middleware, next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch r := req.(type) {
		case *mcp.CallToolRequest:
			res, err := m.OnCallTool(ctx, r, func(ctx context.Context, r *mcp.CallToolRequest) (mcp.Result, error) {
				return next(ctx, method, r)
			})
			return checkResult(method, res, err)
		case *mcp.ReadResourceRequest:
			if err := m.CheckResourceAccess(ctx, r); err != nil {
				return nil, err
			}
			return runHook(ctx, method, r, next, m.OnReadResource)
		case *mcp.GetPromptRequest:
			return runHook(ctx, method, r, next, m.OnGetPrompt)
		case *mcp.ListToolsRequest:
			return runHook(ctx, method, r, next, m.OnListTools)
		case *mcp.ListResourcesRequest:
			return runHook(ctx, method, r, next, m.OnListResources)
		case *mcp.ListResourceTemplatesRequest:
			return runHook(ctx, method, r, next, m.OnListResourceTemplates)
		case *mcp.ListPromptsRequest:
			return runHook(ctx, method, r, next, m.OnListPrompts)
		case *mcp.CompleteRequest:
			return runHook(ctx, method, r, next, m.OnComplete)
		case *DiscoverRequest:
			return runHook(ctx, method, r, next, m.OnDiscover)
		}
		return next(ctx, method, req)
	}
}
