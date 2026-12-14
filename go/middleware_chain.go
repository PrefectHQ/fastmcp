package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// runHook runs a typed hook for req, with a next that runs the rest of the
// chain and checks that it returns the hook's result type.
func runHook[Req mcp.Request, Res mcp.Result](ctx context.Context, method string, req Req, next mcp.MethodHandler,
	hook func(context.Context, Req, CallNext[Req, Res]) (Res, error),
) (mcp.Result, error) {
	res, err := hook(ctx, req, func(ctx context.Context, req Req) (Res, error) {
		var zero Res
		out, err := next(ctx, method, req)
		if err != nil {
			return zero, err
		}
		typed, ok := out.(Res)
		if !ok {
			// Only a generic hook further in can return another type,
			// and this hook has no way to pass it on.
			return zero, &jsonrpc.Error{
				Code:    jsonrpc.CodeInternalError,
				Message: fmt.Sprintf("fastmcp: middleware returned a %T for %s, not a %T", out, method, zero),
			}
		}
		return typed, nil
	})
	return checkResult(method, res, err)
}

// checkResult returns a typed hook's result as an [mcp.Result]. A hook
// that returns neither a result nor an error gets an internal error,
// because the SDK would send a null result, and the dispatcher would page
// a nil list.
func checkResult[Res mcp.Result](method string, res Res, err error) (mcp.Result, error) {
	if err != nil {
		return nil, err
	}
	if isNilResult(res) {
		return nil, noResult(method)
	}
	return res, nil
}

// noResult is the error for a middleware layer that returned neither a
// result nor an error for method.
func noResult(method string) error {
	return &jsonrpc.Error{
		Code:    jsonrpc.CodeInternalError,
		Message: "fastmcp: middleware returned no result for " + method,
	}
}

// isNilResult reports whether res is nil or a nil pointer inside the
// interface. Every mcp.Result is a pointer type, because the method that
// marks one has a pointer receiver.
func isNilResult(res mcp.Result) bool {
	return res == nil || reflect.ValueOf(res).IsNil()
}

// chainKey keys the chainState of the innermost server whose middleware
// chain a request is in.
type chainKey struct{}

// chainState is what a server's middleware chain knows about the request
// it is running.
type chainState struct {
	server *Server
	// terminal is what the chain runs after its last layer: the server's
	// routing. Lookups call it directly, so they run no middleware.
	terminal mcp.MethodHandler
	// req is the request the chain started with, whose session and
	// headers lookups reuse.
	req mcp.Request
}

// atBoundary runs the whole chain and turns what it returns into what the
// SDK sends, whether or not the server has middleware. A panic becomes an
// error, as a panic in a tool does, because the SDK's goroutines do not
// recover, and one panic would end the process.
func (s *Server) atBoundary(method string, req mcp.Request, run func() (mcp.Result, error)) (res mcp.Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			s.logger().Error("fastmcp: a request panicked",
				"method", method, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			res, err = s.chainError(req, fmt.Errorf("fastmcp: the request panicked: %v", p))
		}
	}()
	res, err = run()
	if err != nil {
		return s.chainError(req, err)
	}
	return res, nil
}

// chainError returns what the client gets for an error that leaves the
// middleware chain and the routing inside it, as Python FastMCP's request
// handlers translate one:
//
//   - an error that wraps a *jsonrpc.Error, unless a component handler
//     failed with it: returned as it is, because middleware or the SDK
//     built it for the client, and the SDK sends the code it wraps.
//   - on resources/read, an error that wraps [ErrNotFound]: the
//     protocol's resource-not-found error.
//   - on tools/call, a tool's failure, or an error that wraps an [*Error]:
//     a tool error (isError) with its message, as Python sends a ToolError.
//   - anything else: the error, which the SDK sends with code -32603.
//
// [WithMaskErrorDetails] masks the message here, once, after every
// middleware layer has seen the error; see visible.
func (s *Server) chainError(req mcp.Request, err error) (mcp.Result, error) {
	return s.response(req, err, true)
}

// ErrorResponse returns what s sends a client for err, an error that s's
// middleware chain or routing returned for req: a tool error result, or
// an error whose code and message the client receives. It masks err as
// [WithMaskErrorDetails] makes s mask it, but does not log what it hides.
// A [Telemetry] uses it to record a failure as the client sees it.
func (s *Server) ErrorResponse(req mcp.Request, err error) (mcp.Result, error) {
	return s.response(req, err, false)
}

// response is chainError, which logs the details that masking hides when
// logHidden is true.
func (s *Server) response(req mcp.Request, err error, logHidden bool) (mcp.Result, error) {
	f, failed := errors.AsType[*failure](err)
	// Keep the SDK's sentinel message intact through routing and mounts.
	// Only the wire error identifies the URI the client asked for.
	if r, ok := req.(*mcp.ReadResourceRequest); ok && (errors.Is(err, ErrNotFound) || !failed && sdkRefused(err, "Resource not found")) {
		return nil, missingResource(r.Params.URI)
	}
	if _, ok := errors.AsType[*jsonrpc.Error](err); ok && !failed {
		return nil, err
	}
	_, shown := errors.AsType[*Error](err)
	visible := s.visible(f, err, logHidden)
	if _, ok := req.(*mcp.CallToolRequest); ok && (failed || shown) {
		return errorResult(visible), nil
	}
	return nil, visible
}
