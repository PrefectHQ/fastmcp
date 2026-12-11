package middleware_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/middleware"
)

// slow returns a handler that takes d, then returns err.
func slow(d time.Duration, err error) mcp.MethodHandler {
	return func(context.Context, string, mcp.Request) (mcp.Result, error) {
		time.Sleep(d)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{}, nil
	}
}

func TestTimingLogsHowLongARequestTook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, logs := newLogCapture()
		m := middleware.NewTimingMiddleware(middleware.TimingOptions{Logger: logger})

		_, _ = m.OnRequest(t.Context(), "tools/call", request("x", ""), slow(1500*time.Microsecond, nil))

		if got := logs.messages(); len(got) != 1 || got[0] != "Request tools/call completed in 1.50ms" {
			t.Errorf("logged %q", got)
		}
	})
}

func TestTimingLogsAFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, logs := newLogCapture()
		m := middleware.NewTimingMiddleware(middleware.TimingOptions{Logger: logger})

		_, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), slow(2*time.Millisecond, &jsonrpc.Error{Code: -32000, Message: "refused"}))

		if err == nil {
			t.Fatal("the error was swallowed")
		}
		if got := logs.messages(); len(got) != 1 || got[0] != "Request tools/call failed after 2.00ms: refused" {
			t.Errorf("logged %q", got)
		}
	})
}

func TestTimingDoesNotLogHiddenErrorDetailsUnlessAsked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		masked  bool
		details bool
		want    string
	}{
		{"hidden by default", true, false, "Request tools/call failed after 0.00ms: (*errors.errorString; details hidden)"},
		{"shown on request", true, true, "Request tools/call failed after 0.00ms: connect to db.internal:5432 as admin with password hunter2"},
		{"shown when the server does not mask", false, false, "Request tools/call failed after 0.00ms: connect to db.internal:5432 as admin with password hunter2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logger, logs := newLogCapture()
				m := middleware.NewTimingMiddleware(middleware.TimingOptions{Logger: logger, ErrorDetails: tt.details})

				ctx := t.Context()
				if tt.masked {
					ctx = maskedContext(t)
				}

				_, _ = m.OnRequest(ctx, "tools/call", request("x", ""), failWith(errSecret))

				if got := logs.messages(); len(got) != 1 || got[0] != tt.want {
					t.Errorf("logged %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestDetailedTimingNamesWhatItTimes(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	c := connect(t, nil, middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{Logger: logger}))
	ctx := t.Context()

	_, _ = c.CallTool(ctx, "echo", nil)
	_, _ = c.ReadResource(ctx, "file:///readme")
	_, _ = c.GetPrompt(ctx, "greet", nil)
	_, _ = c.ListTools(ctx)
	_, _ = c.ListResources(ctx)
	_, _ = c.ListResourceTemplates(ctx)
	_, _ = c.ListPrompts(ctx)

	want := []string{
		"Tool 'echo' completed in ",
		"Resource 'file:///readme' completed in ",
		"Prompt 'greet' completed in ",
		"List tools completed in ",
		"List resources completed in ",
		"List resource templates completed in ",
		"List prompts completed in ",
	}
	got := logs.messages()
	for _, prefix := range want {
		if !hasPrefixIn(got, prefix) {
			t.Errorf("no message starts with %q in %q", prefix, got)
		}
	}
}

func TestDetailedTimingLogsAFailure(t *testing.T) {
	t.Parallel()
	logger, logs := newLogCapture()
	c := connect(t, nil, middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{Logger: logger}))

	_, _ = c.CallTool(t.Context(), "polite", nil)

	if got := logs.messages(); !hasPrefixIn(got, "Tool 'polite' failed after ") {
		t.Errorf("logged %q", got)
	}
}

// hasPrefixIn reports whether one of messages starts with prefix.
func hasPrefixIn(messages []string, prefix string) bool {
	return slices.ContainsFunc(messages, func(m string) bool { return strings.HasPrefix(m, prefix) })
}

func TestTimingShowsTheMessagesAMaskingServerSendsAnyway(t *testing.T) {
	t.Parallel()
	limiter := middleware.NewRateLimitingMiddleware(middleware.RateLimitingOptions{RequestsPerSecond: 1, Burst: 1})
	var limited error
	for range 2 {
		_, limited = limiter.OnRequest(t.Context(), "tools/call", request("x", ""), succeed)
	}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"a JSON-RPC error", &jsonrpc.Error{Code: -32000, Message: "refused"}, "Request tools/call failed after 0.00ms: refused"},
		{"a rate limit", limited, "Request tools/call failed after 0.00ms: " + limited.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logger, logs := newLogCapture()
				m := middleware.NewTimingMiddleware(middleware.TimingOptions{Logger: logger})

				_, _ = m.OnRequest(maskedContext(t), "tools/call", request("x", ""), failWith(tt.err))

				if got := logs.messages(); len(got) != 1 || got[0] != tt.want {
					t.Errorf("logged %q, want %q", got, tt.want)
				}
			})
		})
	}
}
