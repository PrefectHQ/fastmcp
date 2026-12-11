package middleware

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// ToolTimeoutOptions configures [ToolTimeoutMiddleware].
type ToolTimeoutOptions struct {
	// Default is the timeout of every tool not named in Tools. Zero means
	// no timeout.
	Default time.Duration
	// Tools gives the timeout of individual tools by name. A zero value
	// means that tool has no timeout, whatever Default is.
	Tools map[string]time.Duration
	// Logger receives a warning for each call that times out. The default
	// is [slog.Default].
	Logger *slog.Logger
}

// ToolTimeoutMiddleware ends a tool call that runs past its timeout, the
// way the [fastmcp.Timeout] tool option does: it uses the same code, so
// the message, the tool error the client gets, and what happens to a tool
// that ignores its deadline are the same. The option, set when the tool is
// registered, is the equivalent of Python FastMCP's per-tool timeout; use
// the middleware for a default across all tools, or to set timeouts apart
// from the code that registers them.
//
// The middleware cancels the context the tool receives when the timeout
// passes, and answers the call at once with a tool error, "Tool 'x'
// execution timed out after 5.0s", that matches [fastmcp.ErrToolTimeout]
// and not [context.DeadlineExceeded], so [IsTransient] does not retry it. A
// tool that does not watch its context keeps running until it returns, and
// the server discards its result and its progress and log records then,
// because Go cannot stop a goroutine from outside; a tool that calls other
// code should pass its context on.
//
// A call that returns before the timeout is untouched. A call that
// started a background task returns at once, so the timeout covers only the
// call itself, not the task.
type ToolTimeoutMiddleware struct {
	fastmcp.BaseMiddleware
	opts   ToolTimeoutOptions
	logger *slog.Logger
}

// NewToolTimeoutMiddleware returns a [ToolTimeoutMiddleware] configured by
// opts. It panics when a timeout is negative.
func NewToolTimeoutMiddleware(opts ToolTimeoutOptions) *ToolTimeoutMiddleware {
	if opts.Default < 0 {
		panic("middleware: NewToolTimeoutMiddleware: Default must not be negative")
	}
	for name, d := range opts.Tools {
		if d < 0 {
			panic(fmt.Sprintf("middleware: NewToolTimeoutMiddleware: the timeout of tool %q must not be negative", name))
		}
	}
	return &ToolTimeoutMiddleware{opts: opts, logger: loggerOrDefault(opts.Logger)}
}

// OnCallTool runs the tool under its timeout.
func (m *ToolTimeoutMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	name := req.Params.Name
	timeout, ok := m.opts.Tools[name]
	if !ok {
		timeout = m.opts.Default
	}
	if timeout == 0 {
		return next(ctx, req)
	}
	res, err := fastmcp.CallToolWithTimeout(ctx, name, timeout, func(limited context.Context) (mcp.Result, error) {
		return next(limited, req)
	})
	if errors.Is(err, fastmcp.ErrToolTimeout) {
		m.logger.Log(ctx, slog.LevelWarn, fmt.Sprintf("Tool '%s' timed out after %s", name, timeout))
	}
	return res, err
}
