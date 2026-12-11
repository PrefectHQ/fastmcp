package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callWithTimeout calls the handler, within the tool's timeout when it has
// one. With a timeout the handler runs on its own goroutine, so the call
// answers at the deadline even when the handler ignores its context. Such
// a handler keeps running with a cancelled context until it returns, and
// its result is dropped. Python FastMCP differs: it cancels an async tool
// at the deadline, but for a sync tool it waits for the worker thread to
// finish before it answers, and rejects the late result.
//
// Once the call has timed out, nothing the late handler does reaches the
// request: its progress and log records are dropped, a push fails with
// push.ErrClosed because the handler's scope has ended, and a panic is
// logged and recovered. Input requests, state, and results only leave the
// handler by its return value, which is dropped.
func (t *toolCall[In, Out]) callWithTimeout(ctx context.Context, args In) (Out, error) {
	if t.timeout <= 0 {
		return t.fn(ctx, args)
	}
	return runWithTimeout(ctx, t.timeout, t.timedOut, func(limited context.Context) (Out, error) {
		return t.fn(limited, args)
	})
}

// CallToolWithTimeout runs call, which makes the tool call for name
// that ctx serves, and ends it at d the way [Timeout] ends a tool's
// handler: it cancels the context call gets, answers at once with the
// same tool error ("Tool 'name' execution timed out after 1.5s", which
// matches [ErrToolTimeout]), and from then on drops the progress and log
// records of whatever call still runs. A call that returns before d, and a
// cancellation from the caller, pass through. It is for middleware that
// sets a timeout from outside the registration, so that it behaves as the
// option does. A d that is not positive means no limit.
func CallToolWithTimeout(ctx context.Context, name string, d time.Duration, call func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
	if d <= 0 {
		return call(ctx)
	}
	t := &toolCall[struct{}, mcp.Result]{name: name, timeout: d}
	res, err := runWithTimeout(ctx, d, t.timedOut, call)
	if _, timedOut := errors.AsType[*timeoutError](err); timedOut {
		// A failure is a tool's own error, which the server turns into a
		// tool error as it does for the option.
		return nil, &failure{call: binding{Method: "tools/call", Name: name}, err: err}
	}
	return res, err
}

// runWithTimeout calls fn with a context that ends at d, on its own
// goroutine, and answers with timedOut() when fn has not returned by then.
func runWithTimeout[Out any](ctx context.Context, d time.Duration, timedOut func() error, fn func(context.Context) (Out, error)) (Out, error) {
	limited, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	r, haveRequest := requestFrom(ctx)
	var gate *gatedSource
	if haveRequest {
		gate = &gatedSource{requestSource: r.src}
		r.src = gate
	}

	type outcome struct {
		out Out
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		out, err := protect(r, func() (Out, error) { return fn(limited) })
		done <- outcome{out, err}
	}()

	var o outcome
	finished := false
	select {
	case o = <-done:
		finished = true
	case <-limited.Done():
	}
	// A handler that returns at the deadline or later has its result
	// dropped, as Python's does.
	if finished && limited.Err() == nil {
		return o.out, o.err
	}
	if gate != nil {
		gate.close()
	}
	var zero Out
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	return zero, timedOut()
}

func (t *toolCall[In, Out]) timedOut() error {
	return &timeoutError{fmt.Sprintf("Tool '%s' execution timed out after %ss", t.name, seconds(t.timeout))}
}

// ErrToolTimeout is what a tool call that ran past its [Timeout] wraps.
// Middleware matches it with [errors.Is]. It deliberately does not match
// [context.DeadlineExceeded]: the handler may still be running, so a retry
// middleware that treated the timeout as a transient deadline would start
// a second copy of it. Python FastMCP's timeout is likewise an MCPError
// with code -32000, not a TimeoutError.
var ErrToolTimeout = errors.New("tool timed out")

// timeoutError is a tool call that ran past its limit. It has Python
// FastMCP's message, and wraps [ErrToolTimeout].
type timeoutError struct{ message string }

func (e *timeoutError) Error() string { return e.message }

func (e *timeoutError) Unwrap() error { return ErrToolTimeout }

// seconds writes d as Python writes a float number of seconds: 5.0, 0.05.
func seconds(d time.Duration) string {
	text := strconv.FormatFloat(d.Seconds(), 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// A gatedSource is a request's source that stops sending once it is
// closed. A call that timed out closes it, so that the handler still
// running cannot send a progress notification or a log record after the
// call has answered. close waits for a send in progress, so none is
// under way once it returns.
type gatedSource struct {
	requestSource
	mu     sync.RWMutex
	closed bool
}

func (g *gatedSource) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

func (g *gatedSource) progress(ctx context.Context, progress, total float64, message string) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.closed {
		g.requestSource.progress(ctx, progress, total, message)
	}
}

func (g *gatedSource) logHandler(ctx context.Context, logger string) slog.Handler {
	h := g.requestSource.logHandler(ctx, logger)
	if h == nil {
		return nil
	}
	return gatedHandler{g, h}
}

// A gatedHandler passes records on until its source is closed.
type gatedHandler struct {
	gate *gatedSource
	next slog.Handler
}

func (h gatedHandler) Enabled(ctx context.Context, level slog.Level) bool {
	h.gate.mu.RLock()
	defer h.gate.mu.RUnlock()
	return !h.gate.closed && h.next.Enabled(ctx, level)
}

func (h gatedHandler) Handle(ctx context.Context, rec slog.Record) error {
	h.gate.mu.RLock()
	defer h.gate.mu.RUnlock()
	if h.gate.closed {
		return nil
	}
	return h.next.Handle(ctx, rec)
}

func (h gatedHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return gatedHandler{h.gate, h.next.WithAttrs(attrs)}
}

func (h gatedHandler) WithGroup(name string) slog.Handler {
	return gatedHandler{h.gate, h.next.WithGroup(name)}
}
