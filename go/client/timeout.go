package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrTimeout is wrapped by the error of a request that the server did not
// answer within the [WithTimeout] limit.
var ErrTimeout = errors.New("the server did not answer within the client's timeout")

// WithTimeout bounds how long the client waits for the server, as Python
// FastMCP's timeout does. It covers:
//
//   - Each response. A request that runs several rounds, because the
//     server asks for input, gets d for each round; the time the client's
//     handlers take to answer between rounds does not count.
//   - A tool call that the server runs as a background task: after the
//     tools/call response, d bounds the whole task, which is its polls,
//     the waits between them, and its input requests, the elicitation
//     handler included. [Client.CallTool] then returns without waiting
//     for a handler that ignores its context.
//
// A request or task past the limit is cancelled and returns an error that
// wraps [ErrTimeout]. A context deadline still bounds the whole call.
//
// It does not cover the streams the client holds open,
// subscriptions/listen and events/stream, or the polls of a [ToolTask]
// beyond each one's response: [ToolTask.Wait] has a limit of its own, and
// ctx bounds [ToolTask.Result]. Over a transport that the client cannot
// read raw messages from (see [ErrRawUnsupported]), d bounds each request
// as a whole, handlers included.
func WithTimeout(d time.Duration) Option {
	return func(s *settings) { s.timeout = d }
}

// unbounded are the requests whose response comes only when a stream the
// client holds open ends.
var unbounded = map[string]bool{
	"subscriptions/listen": true,
	"events/stream":        true,
}

// timeoutMiddleware bounds each request the client sends to d per round
// when the transport is tapped, where the tap starts and stops the clock
// at each request and response, and to d in all otherwise.
func timeoutMiddleware(d time.Duration, tapped bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if unbounded[method] || strings.HasPrefix(method, "notifications/") {
				return next(ctx, method, req)
			}
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			if tapped {
				call := rawCallFrom(ctx)
				if call == nil {
					call = &rawCall{}
					ctx = withRawCall(ctx, call)
				}
				call.round = d
				call.expire = func() { cancel(ErrTimeout) }
			} else {
				timer := time.AfterFunc(d, func() { cancel(ErrTimeout) })
				defer timer.Stop()
			}
			res, err := next(ctx, method, req)
			if err != nil && errors.Is(context.Cause(ctx), ErrTimeout) {
				return nil, fmt.Errorf("client: %s: no answer within %v: %w", method, d, ErrTimeout)
			}
			return res, err
		}
	}
}
