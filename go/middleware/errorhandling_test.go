package middleware_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// timeoutError is a net.Error that reports a timeout.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return false }

var _ net.Error = timeoutError{}

// transformed runs one failing message through the middleware, in the
// context of a request, and returns the JSON-RPC error that comes out.
func transformed(ctx context.Context, t *testing.T, m *middleware.ErrorHandlingMiddleware, method string, err error) *jsonrpc.Error {
	t.Helper()
	_, got := m.OnMessage(ctx, method, request("x", ""), failWith(err))
	rpc, ok := errors.AsType[*jsonrpc.Error](got)
	if !ok {
		t.Fatalf("got %T %v, want a *jsonrpc.Error", got, got)
	}
	return rpc
}

func TestErrorHandlingMapsErrorsToJSONRPCCodes(t *testing.T) {
	t.Parallel()
	_, syntaxErr := func() (int, error) { var v any; return 0, json.Unmarshal([]byte("{"), &v) }()
	_, typeErr := func() (int, error) { var v int; return 0, json.Unmarshal([]byte(`"a"`), &v) }()
	tests := []struct {
		name    string
		method  string
		err     error
		code    int64
		message string
	}{
		{"invalid JSON", "tools/call", fmt.Errorf("decode: %w", syntaxErr), -32602, "Invalid params"},
		{"wrong JSON type", "tools/call", typeErr, -32602, "Invalid params"},
		{"missing resource", "resources/read", fmt.Errorf("%w: a", fastmcp.ErrNotFound), jsonrpc.CodeInvalidParams, "Resource not found"},
		{"missing file", "resources/read", fs.ErrNotExist, jsonrpc.CodeInvalidParams, "Resource not found"},
		{"missing tool", "tools/call", fastmcp.ErrNotFound, -32001, "Not found"},
		{"permission", "tools/call", fs.ErrPermission, -32000, "Permission denied"},
		{"deadline", "tools/call", context.DeadlineExceeded, -32000, "Request timeout"},
		{"file deadline", "tools/call", os.ErrDeadlineExceeded, -32000, "Request timeout"},
		{"network timeout", "tools/call", timeoutError{}, -32000, "Request timeout"},
		{"anything else", "tools/call", errors.New("boom"), -32603, "Internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger, _ := newLogCapture()
			m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger})

			got := transformed(maskedContext(t), t, m, tt.method, tt.err)

			if got.Code != tt.code || got.Message != tt.message {
				t.Errorf("got %d %q, want %d %q", got.Code, got.Message, tt.code, tt.message)
			}
		})
	}
}

func TestErrorHandlingIncludesDetailsOnlyWhenTheClientCouldSeeThem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		masked  bool
		details bool
		err     error
		want    string
	}{
		{"hidden", true, false, errSecret, "Internal error"},
		{"a message for the caller", true, false, fastmcp.Errorf("the quantity must be positive"), "Internal error: the quantity must be positive"},
		{"asked for", true, true, errSecret, "Internal error: " + errSecret.Error()},
		{"not masked", false, false, errSecret, "Internal error: " + errSecret.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger, _ := newLogCapture()
			m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger, ErrorDetails: tt.details})

			ctx := t.Context()
			if tt.masked {
				ctx = maskedContext(t)
			}

			if got := transformed(ctx, t, m, "tools/call", tt.err); got.Message != tt.want {
				t.Errorf("message = %q, want %q", got.Message, tt.want)
			}
		})
	}
}

func TestErrorHandlingLeavesAJSONRPCErrorAsItIs(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger})
	original := &jsonrpc.Error{Code: -32000, Message: "refused"}

	_, err := m.OnMessage(t.Context(), "tools/call", request("x", ""), failWith(fmt.Errorf("wrapped: %w", original)))

	if !errors.Is(err, original) || err.Error() != "wrapped: refused" {
		t.Errorf("got %v, want the original error", err)
	}
}

func TestErrorHandlingKeepsErrorsWhenAskedTo(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger, KeepErrors: true})

	_, err := m.OnMessage(t.Context(), "tools/call", request("x", ""), failWith(errSecret))

	if !errors.Is(err, errSecret) {
		t.Errorf("got %v, want the original error", err)
	}
}

func TestErrorHandlingPassesResultsThrough(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger})

	res, err := m.OnMessage(t.Context(), "tools/call", request("x", ""), succeed)

	if err != nil || res == nil || len(logs.all()) != 0 {
		t.Errorf("got %v, %v, and %d log records", res, err, len(logs.all()))
	}
}

func TestErrorHandlingLogsEachErrorAsTheServerShowsIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		masked bool
		want   string
	}{
		{"masked", true, "Error in tools/call: *errors.errorString: (*errors.errorString; details hidden)"},
		{"not masked", false, "Error in tools/call: *errors.errorString: " + errSecret.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			logger, logs := newLogCapture()
			m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger})
			ctx := t.Context()
			if tt.masked {
				ctx = maskedContext(t)
			}

			_, _ = m.OnMessage(ctx, "tools/call", request("x", ""), failWith(errSecret))

			got := logs.all()
			if len(got) != 1 || got[0].msg != tt.want || got[0].level != slog.LevelError {
				t.Errorf("logged %+v, want one error %q", got, tt.want)
			}
		})
	}
}

func TestErrorHandlingLogsDetailsWhenAsked(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger, ErrorDetails: true})

	_, _ = m.OnMessage(maskedContext(t), "tools/call", request("x", ""), failWith(errSecret))

	if got := logs.text(); !strings.Contains(got, "hunter2") {
		t.Errorf("logged %q, want the details", got)
	}
}

func TestErrorHandlingAddsAStackWhenAsked(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger, StackTrace: true})

	_, _ = m.OnMessage(t.Context(), "tools/call", request("x", ""), failWith(errSecret))

	if got := logs.text(); !strings.Contains(got, "goroutine ") || !strings.Contains(got, "OnMessage") {
		t.Errorf("logged %q, want a stack", got)
	}
}

func TestErrorHandlingCallsTheCallbackWithTheOriginalError(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	var gotErr error
	var gotMethod string
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{
		Logger:   logger,
		Callback: func(err error, method string) { gotErr, gotMethod = err, method },
	})

	_, _ = m.OnMessage(t.Context(), "tools/call", request("x", ""), failWith(errSecret))

	if !errors.Is(gotErr, errSecret) || gotMethod != "tools/call" {
		t.Errorf("callback got %v, %q", gotErr, gotMethod)
	}
}

func TestErrorHandlingCountsErrorsByTypeAndMethod(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger})

	for range 2 {
		_, _ = m.OnMessage(t.Context(), "tools/call", request("x", ""), failWith(errSecret))
	}
	_, _ = m.OnMessage(t.Context(), "prompts/get", request("x", ""), failWith(fs.ErrNotExist))

	stats := m.ErrorStats()
	if stats["*errors.errorString:tools/call"] != 2 || stats["*errors.errorString:prompts/get"] != 1 || len(stats) != 2 {
		t.Errorf("stats = %v", stats)
	}
	stats["*errors.errorString:tools/call"] = 99
	if m.ErrorStats()["*errors.errorString:tools/call"] != 2 {
		t.Error("ErrorStats returned the middleware's own map")
	}
}

func TestErrorHandlingKeepsTheStatsMapBounded(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger})

	for i := range 1005 {
		_, _ = m.OnMessage(t.Context(), "custom/"+strconv.Itoa(i), request("x", ""), failWith(errSecret))
	}

	stats := m.ErrorStats()
	if len(stats) != 1000 || stats["<other>"] != 6 {
		t.Errorf("%d entries, <other> = %d; want 1000 and 6", len(stats), stats["<other>"])
	}
}

func TestErrorHandlingTurnsAToolFailureIntoAProtocolError(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	c := connect(t, []fastmcp.ServerOption{fastmcp.WithMaskErrorDetails()},
		middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{Logger: logger}))

	_, err := c.CallTool(t.Context(), "leaky", nil)

	var rpc *jsonrpc.Error
	if !errors.As(err, &rpc) || rpc.Code != -32603 || rpc.Message != "Internal error" {
		t.Errorf("got %v, want a -32603 Internal error with nothing hidden in it", err)
	}
}
