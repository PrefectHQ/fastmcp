package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

const (
	// maxErrorStats caps the entries of [ErrorHandlingMiddleware.ErrorStats].
	maxErrorStats = 1000
	// otherErrorStats counts the errors that would pass the cap.
	otherErrorStats = "<other>"
	// codeNotFound is Python FastMCP's code for a missing component other
	// than a resource.
	codeNotFound = -32001
	// codeServerError is the JSON-RPC implementation-defined code Python
	// FastMCP uses for permission and timeout errors.
	codeServerError = -32000
)

// ErrorHandlingOptions configures [ErrorHandlingMiddleware]. The zero
// value logs to [slog.Default] and transforms errors.
type ErrorHandlingOptions struct {
	// Logger receives one error message per failed message. The default
	// is [slog.Default].
	Logger *slog.Logger
	// StackTrace adds the stack of the goroutine that ran the middleware
	// to each message. It shows where the error was observed, not where
	// it arose.
	StackTrace bool
	// Callback is called once for each error, with the method that
	// failed, before the error is transformed. It gets the original
	// error, whatever the server's masking: it is your code, and decides
	// what to do with the details. A panic in Callback is not recovered.
	Callback func(err error, method string)
	// KeepErrors leaves every error as it is, where by default the
	// middleware turns an error that is not a JSON-RPC error into one.
	KeepErrors bool
	// ErrorDetails puts the full text of an error in the log message and
	// in the JSON-RPC error the middleware builds, even when the server
	// masks error details. When the server masks
	// ([fastmcp.WithMaskErrorDetails]), only the text a client could see
	// is used by default, and any other error shows just what kind of
	// error it was ("Internal error"), because Go middleware sees an error
	// before the server masks it, and a transformed error is not masked
	// afterward. When the server does not mask, the full text is used
	// whatever this says, because clients see it anyway.
	ErrorDetails bool
}

// ErrorHandlingMiddleware logs every error that leaves the rest of the
// chain, counts it by type and method, and turns errors into JSON-RPC
// errors with the codes of Python FastMCP's ErrorHandlingMiddleware. It
// is that middleware.
//
// An error that wraps a *jsonrpc.Error stays as it is. Any other error
// becomes one, by what it wraps:
//
//   - invalid JSON ([*json.SyntaxError], [*json.UnmarshalTypeError]):
//     -32602, "Invalid params".
//   - [fastmcp.ErrNotFound] or [fs.ErrNotExist]: for resources/read,
//     the protocol's resource-not-found code, "Resource not found";
//     otherwise -32001, "Not found".
//   - [fs.ErrPermission]: -32000, "Permission denied".
//   - a timeout ([context.DeadlineExceeded], [os.ErrDeadlineExceeded], or a
//     [net.Error] whose Timeout reports true): -32000, "Request timeout".
//   - anything else: -32603, "Internal error".
//
// A tool that fails reaches the middleware as an error, so the middleware
// turns it into a protocol error, where the server alone would send a tool
// result with isError set. Python does the same. Set KeepErrors to keep
// the middleware's logging and counting without that change.
type ErrorHandlingMiddleware struct {
	fastmcp.BaseMiddleware
	opts   ErrorHandlingOptions
	logger *slog.Logger

	mu    sync.Mutex
	stats map[string]int
}

// NewErrorHandlingMiddleware returns an [ErrorHandlingMiddleware]
// configured by opts.
func NewErrorHandlingMiddleware(opts ErrorHandlingOptions) *ErrorHandlingMiddleware {
	return &ErrorHandlingMiddleware{opts: opts, logger: loggerOrDefault(opts.Logger), stats: map[string]int{}}
}

// OnMessage logs, counts, and transforms the errors of the rest of the
// chain.
func (m *ErrorHandlingMiddleware) OnMessage(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	res, err := next(ctx, method, req)
	if err == nil {
		return res, nil
	}
	m.record(ctx, method, err)
	if m.opts.Callback != nil {
		m.opts.Callback(err, method)
	}
	return res, m.transform(ctx, method, err)
}

// ErrorStats returns how many errors the middleware has seen, by
// "<type>:<method>", such as "*net.OpError:tools/call". The type is the
// innermost error's. The map holds at most 1000 entries; errors past that
// count together under "<other>". The caller owns the returned map.
func (m *ErrorHandlingMiddleware) ErrorStats() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int, len(m.stats))
	for k, v := range m.stats {
		out[k] = v
	}
	return out
}

func (m *ErrorHandlingMiddleware) record(ctx context.Context, method string, err error) {
	key := errorType(err) + ":" + method
	m.mu.Lock()
	switch _, seen := m.stats[key]; {
	case seen:
		m.stats[key]++
	case len(m.stats) < maxErrorStats-1:
		m.stats[key] = 1
	default:
		// Methods come from incoming requests, so a client that sends a new
		// one each time must not grow the map without bound.
		m.stats[otherErrorStats]++
	}
	m.mu.Unlock()

	text := fmt.Sprintf("Error in %s: %s: %s", method, errorType(err), loggable(ctx, err, m.opts.ErrorDetails))
	if m.opts.StackTrace {
		text += "\n" + string(debug.Stack())
	}
	m.logger.Log(ctx, slog.LevelError, text)
}

// transform returns the error the client gets for err.
func (m *ErrorHandlingMiddleware) transform(ctx context.Context, method string, err error) error {
	if m.opts.KeepErrors {
		return err
	}
	if _, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return err
	}
	code, prefix := classify(method, err)
	message := prefix
	if showsDetails(ctx, m.opts.ErrorDetails) {
		message = prefix + ": " + err.Error()
	} else if text, ok := safeText(err); ok {
		message = prefix + ": " + text
	}
	return &jsonrpc.Error{Code: code, Message: message}
}

// classify returns the JSON-RPC code and message prefix for err.
func classify(method string, err error) (int64, string) {
	var syntax *json.SyntaxError
	var typed *json.UnmarshalTypeError
	var network net.Error
	switch {
	case errors.As(err, &syntax), errors.As(err, &typed):
		return jsonrpc.CodeInvalidParams, "Invalid params"
	case errors.Is(err, fastmcp.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		if strings.HasPrefix(method, "resources/") {
			return jsonrpc.CodeInvalidParams, "Resource not found"
		}
		return codeNotFound, "Not found"
	case errors.Is(err, fs.ErrPermission):
		return codeServerError, "Permission denied"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.As(err, &network) && network.Timeout():
		return codeServerError, "Request timeout"
	}
	return jsonrpc.CodeInternalError, "Internal error"
}
