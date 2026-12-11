package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// TimingOptions configures [TimingMiddleware] and
// [DetailedTimingMiddleware]. The zero value logs at info level to
// [slog.Default].
type TimingOptions struct {
	// Logger receives the messages. The default is [slog.Default].
	Logger *slog.Logger
	// Level is the level of every message. The zero value is
	// [slog.LevelInfo].
	Level slog.Level
	// ErrorDetails puts the full text of a failure in its message even
	// when the server masks error details, as for
	// [LoggingOptions.ErrorDetails].
	ErrorDetails bool
}

// A stopwatch logs how long an operation took.
type stopwatch struct {
	opts   TimingOptions
	logger *slog.Logger
}

func newStopwatch(opts TimingOptions) stopwatch {
	return stopwatch{opts: opts, logger: loggerOrDefault(opts.Logger)}
}

// timeOperation runs operation and logs "<label> completed in 1.23ms", or
// "<label> failed after 1.23ms: <error>".
func timeOperation[Res any](ctx context.Context, w stopwatch, label string, operation func() (Res, error)) (Res, error) {
	began := time.Now()
	res, err := operation()
	ms := float64(time.Since(began)) / float64(time.Millisecond)
	if err != nil {
		w.logger.Log(ctx, w.opts.Level, fmt.Sprintf("%s failed after %.2fms: %s", label, ms, loggable(ctx, err, w.opts.ErrorDetails)))
		return res, err
	}
	w.logger.Log(ctx, w.opts.Level, fmt.Sprintf("%s completed in %.2fms", label, ms))
	return res, nil
}

// TimingMiddleware logs how long each request takes, as
// "Request tools/call completed in 1.23ms" or "Request tools/call failed
// after 1.23ms: ...". Notifications are not timed. It is Python
// FastMCP's TimingMiddleware.
type TimingMiddleware struct {
	fastmcp.BaseMiddleware
	watch stopwatch
}

// NewTimingMiddleware returns a [TimingMiddleware] configured by opts.
func NewTimingMiddleware(opts TimingOptions) *TimingMiddleware {
	return &TimingMiddleware{watch: newStopwatch(opts)}
}

// OnRequest times the rest of the chain.
func (m *TimingMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	return timeOperation(ctx, m.watch, "Request "+method, func() (mcp.Result, error) {
		return next(ctx, method, req)
	})
}

// DetailedTimingMiddleware logs how long each tool call, resource read,
// prompt get, and list takes, named for what it ran: "Tool 'add' completed
// in 1.23ms", "Resource 'file:///a' failed after 1.23ms: ...", "List
// tools completed in 1.23ms". It is Python FastMCP's
// DetailedTimingMiddleware.
type DetailedTimingMiddleware struct {
	fastmcp.BaseMiddleware
	watch stopwatch
}

// NewDetailedTimingMiddleware returns a [DetailedTimingMiddleware]
// configured by opts.
func NewDetailedTimingMiddleware(opts TimingOptions) *DetailedTimingMiddleware {
	return &DetailedTimingMiddleware{watch: newStopwatch(opts)}
}

// OnCallTool times the tool call.
func (m *DetailedTimingMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return timeOperation(ctx, m.watch, fmt.Sprintf("Tool '%s'", req.Params.Name), func() (mcp.Result, error) {
		return next(ctx, req)
	})
}

// OnReadResource times the resource read.
func (m *DetailedTimingMiddleware) OnReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next fastmcp.CallNext[*mcp.ReadResourceRequest, *mcp.ReadResourceResult]) (*mcp.ReadResourceResult, error) {
	return timeOperation(ctx, m.watch, fmt.Sprintf("Resource '%s'", req.Params.URI), func() (*mcp.ReadResourceResult, error) {
		return next(ctx, req)
	})
}

// OnGetPrompt times the prompt get.
func (m *DetailedTimingMiddleware) OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next fastmcp.CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	return timeOperation(ctx, m.watch, fmt.Sprintf("Prompt '%s'", req.Params.Name), func() (*mcp.GetPromptResult, error) {
		return next(ctx, req)
	})
}

// OnListTools times the tool listing.
func (m *DetailedTimingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	return timeOperation(ctx, m.watch, "List tools", func() (*mcp.ListToolsResult, error) {
		return next(ctx, req)
	})
}

// OnListResources times the resource listing.
func (m *DetailedTimingMiddleware) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next fastmcp.CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	return timeOperation(ctx, m.watch, "List resources", func() (*mcp.ListResourcesResult, error) {
		return next(ctx, req)
	})
}

// OnListResourceTemplates times the resource template listing.
func (m *DetailedTimingMiddleware) OnListResourceTemplates(ctx context.Context, req *mcp.ListResourceTemplatesRequest, next fastmcp.CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error) {
	return timeOperation(ctx, m.watch, "List resource templates", func() (*mcp.ListResourceTemplatesResult, error) {
		return next(ctx, req)
	})
}

// OnListPrompts times the prompt listing.
func (m *DetailedTimingMiddleware) OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next fastmcp.CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	return timeOperation(ctx, m.watch, "List prompts", func() (*mcp.ListPromptsResult, error) {
		return next(ctx, req)
	})
}
