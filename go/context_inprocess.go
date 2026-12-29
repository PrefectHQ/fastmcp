package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ListTools returns every tool the server lists, as a client's tools/list
// would see it: the server's own tools and its providers', after every
// middleware layer has had its say, and all in one list, with no paging.
// It is for a handler or a middleware layer that has to know what the
// server offers. It returns [ErrNoRequest] outside a request.
//
// The call goes through the middleware chain like a request from a
// client, so a layer that calls ListTools while handling tools/list calls
// itself until the nesting limit, 32 calls deep, fails it. [LookupTool] answers one name without running
// middleware.
//
// In a tool that a provider's transform serves ([WithTransforms]), such as
// the search tool of a search transform given to a mounted server, it
// lists the provider's tools through its transforms, without the server's
// middleware, so the tool sees the provider it belongs to.
func ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	if scope, ok := scopeOf(ctx); ok {
		return scope.listTools(ctx)
	}
	res, err := serveInProcess[*mcp.ListToolsResult](ctx, "tools/list",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.ListToolsRequest{Session: ss, Extra: extra, Params: &mcp.ListToolsParams{}}
		})
	if err != nil {
		return nil, err
	}
	return res.Tools, nil
}

// ListResources returns every fixed resource the server lists, as
// [ListTools] returns tools. Python FastMCP's list_resources.
func ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	res, err := serveInProcess[*mcp.ListResourcesResult](ctx, "resources/list",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.ListResourcesRequest{Session: ss, Extra: extra, Params: &mcp.ListResourcesParams{}}
		})
	if err != nil {
		return nil, err
	}
	return res.Resources, nil
}

// ListResourceTemplates returns every resource template the server lists,
// as [ListTools] returns tools.
func ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	res, err := serveInProcess[*mcp.ListResourceTemplatesResult](ctx, "resources/templates/list",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.ListResourceTemplatesRequest{Session: ss, Extra: extra, Params: &mcp.ListResourceTemplatesParams{}}
		})
	if err != nil {
		return nil, err
	}
	return res.ResourceTemplates, nil
}

// ListPrompts returns every prompt the server lists, as [ListTools]
// returns tools. Python FastMCP's list_prompts.
func ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	res, err := serveInProcess[*mcp.ListPromptsResult](ctx, "prompts/list",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.ListPromptsRequest{Session: ss, Extra: extra, Params: &mcp.ListPromptsParams{}}
		})
	if err != nil {
		return nil, err
	}
	return res.Prompts, nil
}

// ReadResource reads the resource at uri from this server, as a client's
// resources/read would: through the middleware chain, to the server's own
// resources and templates and then its providers. It is Python FastMCP's
// ctx.read_resource. Use it to build one resource from another.
//
// It returns [ErrNoRequest] outside a request, an error that wraps
// [ErrNotFound] when no resource has the URI, and what the handler or a
// middleware layer returned otherwise, as a Go error and not as the
// client would see it, so masking ([WithMaskErrorDetails]) does not apply.
// A resource that asks the client for input returns a [NeedInput] error,
// which a handler returns to pass the requests on to its client: the next
// round of the request sends the client's answers back to the resource.
//
// Calls nest at most 32 deep, so a resource that reads itself, or a layer
// that calls ReadResource while handling resources/read, gets an error and
// not a stack overflow. After [Server.Shutdown] begins, every in-process call
// returns [ErrShutdown], including one from a context that [Detach] kept
// past its request.
func ReadResource(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	responses, state := innerRound(ctx, "resources/read", uri)
	res, err := serveInProcess[*mcp.ReadResourceResult](ctx, "resources/read",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.ReadResourceRequest{Session: ss, Extra: extra, Params: &mcp.ReadResourceParams{
				URI: uri, InputResponses: responses, RequestState: state,
			}}
		})
	if err == nil && len(res.InputRequests) > 0 {
		return nil, askThrough(ctx, "resources/read", uri, res.InputRequests, res.RequestState)
	}
	return res, notFound(err, "Resource not found")
}

// GetPrompt renders the prompt with the given name and arguments from this
// server, as a client's prompts/get would, through the middleware chain.
// It is Python FastMCP's ctx.get_prompt. It returns the errors that
// [ReadResource] does, with [ErrNotFound] for an unknown prompt.
func GetPrompt(ctx context.Context, name string, arguments map[string]string) (*mcp.GetPromptResult, error) {
	responses, state := innerRound(ctx, "prompts/get", name)
	res, err := serveInProcess[*mcp.GetPromptResult](ctx, "prompts/get",
		func(ss *mcp.ServerSession, extra *mcp.RequestExtra) mcp.Request {
			return &mcp.GetPromptRequest{Session: ss, Extra: extra, Params: &mcp.GetPromptParams{
				Name: name, Arguments: arguments, InputResponses: responses, RequestState: state,
			}}
		})
	if err == nil && len(res.InputRequests) > 0 {
		return nil, askThrough(ctx, "prompts/get", name, res.InputRequests, res.RequestState)
	}
	return res, notFound(err, fmt.Sprintf("unknown prompt %q", name))
}

// innerStateKey keys, in the state of the request that made it, the
// sealed state of an in-process call that asked the client for input.
func innerStateKey(method, name string) string {
	return "fastmcp/in-process/" + method + "/" + name
}

// askThrough returns the error for an in-process call that asked the
// client for input: a [NeedInput] error with the call's requests, which
// the handler returns to pass them on, as Python FastMCP passes them
// through. The call's state waits in the request's own, and the next
// round sends the client's answers back with it, through [innerRound].
func askThrough(ctx context.Context, method, name string, requests mcp.InputRequestMap, state string) error {
	if r, ok := requestFrom(ctx); ok {
		raw, _ := json.Marshal(state)
		r.putState(innerStateKey(method, name), raw)
	}
	return NeedInput(requests)
}

// innerRound returns the answers and state to send with an in-process
// call that asked the client for input on an earlier round of the request
// in ctx, and none when it did not ask.
func innerRound(ctx context.Context, method, name string) (mcp.InputResponseMap, string) {
	r, ok := requestFrom(ctx)
	if !ok {
		return nil, ""
	}
	raw, ok := r.getState(innerStateKey(method, name))
	if !ok {
		return nil, ""
	}
	var state string
	_ = json.Unmarshal(raw, &state)
	return r.responses, state
}

// ErrShutdown is the error from the in-process calls, such as
// [ReadResource], once [Server.Shutdown] has begun. A call from a context
// that outlives its request, such as a background task's, would otherwise
// run after Shutdown has stopped the extensions and providers it uses.
// [Server.Start] allows them again.
var ErrShutdown = errors.New("fastmcp: the server has shut down")

// maxInProcessDepth is how many in-process calls may nest, such as a
// resource that reads another that reads another. A resource that reads
// itself fails at this depth with an error instead of overflowing the
// stack, which no recover can catch.
const maxInProcessDepth = 32

type inProcessDepthKey struct{}

// nestedContext keeps the caller's request details and visibility rules.
// Middleware and providers run before a typed handler starts its own round.
// Give them fresh state too, so they cannot change the caller's next round.
func nestedContext(ctx context.Context) context.Context {
	ctx = withoutScope(ctx)
	if r, ok := requestFrom(ctx); ok {
		return withRequest(ctx, &request{server: r.server, src: r.src, rules: r.rules})
	}
	return ctx
}

// serveInProcess runs a request that the handler makes of its own server
// through the server's middleware chain and routing. The chain state of
// the request being handled supplies the server and the routing, and the
// new request reuses that request's session and headers, so a provider
// that answers by caller sees the same caller.
func serveInProcess[R mcp.Result](ctx context.Context, method string,
	build func(*mcp.ServerSession, *mcp.RequestExtra) mcp.Request,
) (R, error) {
	var zero R
	state, ok := ctx.Value(chainKey{}).(*chainState)
	if !ok {
		return zero, ErrNoRequest
	}
	if state.server.shutDown.Load() {
		return zero, ErrShutdown
	}
	ctx = nestedContext(ctx)
	depth, _ := ctx.Value(inProcessDepthKey{}).(int)
	if depth >= maxInProcessDepth {
		return zero, fmt.Errorf("fastmcp: in-process calls nest too deeply (more than %d), so a component probably reads itself", maxInProcessDepth)
	}
	ctx = context.WithValue(ctx, inProcessDepthKey{}, depth+1)
	session, _ := state.req.GetSession().(*mcp.ServerSession)
	req := build(session, state.req.GetExtra())
	ctx = withInProcessCall(ctx, state.server, req)
	if r, inRequest := requestFrom(ctx); inRequest && r.rules != nil {
		// A handler can run long after its request read the caller's
		// rules, so each call in process reads them again.
		r.rules.forget()
	}
	res, err := state.server.serveChain(ctx, method, req, state.terminal)
	if err != nil {
		return zero, err
	}
	typed, ok := res.(R)
	if !ok || isNilResult(typed) {
		return zero, fmt.Errorf("fastmcp: %s returned a %T, not a %T", method, res, zero)
	}
	return typed, nil
}

// notFound makes the SDK's refusal for an unknown component, an
// invalid-params error with message, also match [ErrNotFound].
func notFound(err error, message string) error {
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok && rpcErr.Code == jsonrpc.CodeInvalidParams && rpcErr.Message == message {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return err
}
