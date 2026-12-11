package middleware

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

const (
	defaultMaxResponseSize  = 1_000_000
	defaultTruncationSuffix = "\n\n[Response truncated due to size limit]"
)

// ResponseLimitingOptions configures [ResponseLimitingMiddleware].
type ResponseLimitingOptions struct {
	// MaxSize is the largest tool result, as encoded JSON in bytes, that
	// is sent whole. Zero means 1,000,000. It panics when negative.
	MaxSize int
	// TruncationSuffix ends the text of a truncated result. The default
	// is "\n\n[Response truncated due to size limit]".
	TruncationSuffix string
	// Tools lists the tools to limit by name. A nil list limits every
	// tool.
	Tools []string
	// Logger receives a warning for each truncated result. The default
	// is [slog.Default].
	Logger *slog.Logger
}

// ResponseLimitingMiddleware cuts a tool result that is too large down to
// a single text block that fits. It joins the result's text blocks (or
// uses the result's JSON when it has none), keeps the longest prefix that
// leaves the whole result within MaxSize with the suffix added, and
// keeps the result's _meta and isError. Structured content and other
// blocks are dropped. It is Python FastMCP's ResponseLimitingMiddleware.
//
// Truncated text cannot match a tool's output schema, so the middleware
// also hides the output schema of the tools it limits from tools/list, as
// Python does.
//
// A result that is not a tool result, such as a background task's, or
// that asks the client for input, is left alone.
type ResponseLimitingMiddleware struct {
	fastmcp.BaseMiddleware
	opts   ResponseLimitingOptions
	logger *slog.Logger
}

// NewResponseLimitingMiddleware returns a [ResponseLimitingMiddleware]
// configured by opts. It panics when MaxSize is negative.
func NewResponseLimitingMiddleware(opts ResponseLimitingOptions) *ResponseLimitingMiddleware {
	if opts.MaxSize < 0 {
		panic("middleware: NewResponseLimitingMiddleware: MaxSize must not be negative")
	}
	if opts.MaxSize == 0 {
		opts.MaxSize = defaultMaxResponseSize
	}
	if opts.TruncationSuffix == "" {
		opts.TruncationSuffix = defaultTruncationSuffix
	}
	return &ResponseLimitingMiddleware{opts: opts, logger: loggerOrDefault(opts.Logger)}
}

func (m *ResponseLimitingMiddleware) limits(tool string) bool {
	return m.opts.Tools == nil || slices.Contains(m.opts.Tools, tool)
}

// OnListTools removes the output schema of every limited tool. The tools
// and the list may be shared with other requests, so it copies what it
// changes.
func (m *ResponseLimitingMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next fastmcp.CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	hides := func(t *mcp.Tool) bool { return t.OutputSchema != nil && m.limits(t.Name) }
	if !slices.ContainsFunc(res.Tools, hides) {
		return res, nil
	}
	out := *res
	out.Tools = make([]*mcp.Tool, len(res.Tools))
	for i, t := range res.Tools {
		if hides(t) {
			copied := *t
			copied.OutputSchema = nil
			t = &copied
		}
		out.Tools[i] = t
	}
	return &out, nil
}

// OnCallTool truncates a result over the limit.
func (m *ResponseLimitingMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	result, ok := res.(*mcp.CallToolResult)
	if !ok || result.InputRequests != nil || result.RequestState != "" || !m.limits(req.Params.Name) {
		return res, nil
	}
	size, ok := encodedSize(result)
	if !ok || size <= m.opts.MaxSize {
		return res, nil
	}
	m.logger.Log(ctx, slog.LevelWarn, "Tool response exceeds size limit, truncating",
		"tool", req.Params.Name, "size", size, "max_size", m.opts.MaxSize)

	var texts []string
	for _, c := range result.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	var text string
	if len(texts) > 0 {
		text = strings.Join(texts, "\n\n")
	} else {
		data, _ := json.Marshal(result)
		text = strings.ToValidUTF8(string(data), "�")
	}
	return m.truncate(text, result), nil
}

// truncate returns a result with the longest prefix of text that, with the
// suffix, fits MaxSize. When even the suffix does not fit, it returns the
// suffix, because MaxSize is too small to hold any content.
func (m *ResponseLimitingMiddleware) truncate(text string, original *mcp.CallToolResult) *mcp.CallToolResult {
	build := func(prefix string) *mcp.CallToolResult {
		return &mcp.CallToolResult{
			Meta:    original.Meta,
			IsError: original.IsError,
			Content: []mcp.Content{&mcp.TextContent{Text: prefix + m.opts.TruncationSuffix}},
		}
	}
	runes := []rune(text)
	// Cut by characters so a multi-byte sequence stays whole.
	low, high := 0, len(runes)
	for low < high {
		mid := (low + high + 1) / 2
		if size, ok := encodedSize(build(string(runes[:mid]))); ok && size <= m.opts.MaxSize {
			low = mid
		} else {
			high = mid - 1
		}
	}
	return build(string(runes[:low]))
}

// encodedSize returns the length of the result's JSON, and false when it
// does not encode.
func encodedSize(res *mcp.CallToolResult) (int, bool) {
	data, err := json.Marshal(res)
	return len(data), err == nil
}
