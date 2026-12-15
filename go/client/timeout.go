package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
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
// ctx bounds [ToolTask.Result]. On a transport without raw messages
// (see [ErrRawUnsupported]), retries without input handlers share a limit.
func WithTimeout(d time.Duration) Option {
	return func(s *settings) { s.timeout = d }
}

// unbounded are the requests whose response comes only when a stream the
// client holds open ends.
var unbounded = map[string]bool{
	"subscriptions/listen": true,
	"events/stream":        true,
}

// timeoutMiddleware times each response at the transport when possible.
// Otherwise the SDK's receiving middleware marks the input rounds.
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
				round := &roundTimer{timer: time.AfterFunc(d, func() { cancel(ErrTimeout) }), limit: d}
				defer round.timer.Stop()
				ctx = context.WithValue(ctx, roundTimerKey{}, round)
			}
			res, err := next(ctx, method, req)
			if err != nil && errors.Is(context.Cause(ctx), ErrTimeout) {
				return nil, fmt.Errorf("client: %s: no answer within %v: %w", method, d, ErrTimeout)
			}
			return res, err
		}
	}
}

type roundTimerKey struct{}

// The SDK runs all input handlers for one response concurrently. Each
// gets the outgoing request's context. Only the last one to finish can
// restart the timer for the next response.
type roundTimer struct {
	mu       sync.Mutex
	timer    *time.Timer
	limit    time.Duration
	handlers int
}

func pauseForInput(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if round, ok := ctx.Value(roundTimerKey{}).(*roundTimer); ok {
			round.mu.Lock()
			round.timer.Stop()
			round.handlers++
			round.mu.Unlock()
			defer round.resume()
		}
		return next(ctx, method, req)
	}
}

func (r *roundTimer) resume() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers--
	if r.handlers == 0 {
		r.timer.Reset(r.limit)
	}
}
