package middleware_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// timedTool returns a next that works for d, or until its context ends, and
// then returns a result, as a tool that checks its context.
func timedTool(d time.Duration) fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result] {
	return func(ctx context.Context, _ *mcp.CallToolRequest) (mcp.Result, error) {
		select {
		case <-time.After(d):
			return &mcp.CallToolResult{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// ignoringTool returns a next that sleeps for d without looking at its
// context.
func ignoringTool(d time.Duration) fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result] {
	return func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		time.Sleep(d)
		return &mcp.CallToolResult{}, nil
	}
}

func TestToolTimeoutEndsACallThatRunsTooLong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, logs := newLogCapture()
		m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Logger: logger, Default: 5 * time.Second})

		_, err := m.OnCallTool(t.Context(), request("slow", ""), timedTool(time.Minute))

		if !errors.Is(err, fastmcp.ErrToolTimeout) || errors.Is(err, context.DeadlineExceeded) ||
			err.Error() != "Tool 'slow' execution timed out after 5.0s" {
			t.Errorf("got %v, want the timeout error that names the tool and the timeout", err)
		}
		if got := logs.messages(); len(got) != 1 || got[0] != "Tool 'slow' timed out after 5s" {
			t.Errorf("logged %q", got)
		}
	})
}

func TestToolTimeoutDiscardsTheResultOfAToolThatIgnoresItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Logger: logger, Default: time.Second})

		res, err := m.OnCallTool(t.Context(), request("slow", ""), ignoringTool(2*time.Second))

		if res != nil || err == nil {
			t.Errorf("got %v, %v, want the timeout error", res, err)
		}
		// Let the tool that ignored its context finish inside the bubble.
		time.Sleep(2 * time.Second)
	})
}

func TestToolTimeoutLeavesAFastCallAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Logger: logger, Default: 5 * time.Second})

		res, err := m.OnCallTool(t.Context(), request("fast", ""), timedTool(time.Second))

		if err != nil || res == nil {
			t.Errorf("got %v, %v", res, err)
		}
	})
}

func TestToolTimeoutUsesTheTimeoutOfTheTool(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		tool    string
		timeout bool
	}{
		{"a tool with its own timeout", "quick", true},
		{"a tool without one gets the default", "other", false},
		{"a tool with a zero timeout has none", "unlimited", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logger, _ := newLogCapture()
				m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{
					Logger:  logger,
					Default: time.Hour,
					Tools:   map[string]time.Duration{"quick": time.Second, "unlimited": 0},
				})

				_, err := m.OnCallTool(t.Context(), request(tt.tool, ""), timedTool(time.Minute))

				if timedOut := err != nil; timedOut != tt.timeout {
					t.Errorf("timed out = %v, want %v (error %v)", timedOut, tt.timeout, err)
				}
			})
		})
	}
}

func TestToolTimeoutDoesNothingWithoutATimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{})

		res, err := m.OnCallTool(t.Context(), request("slow", ""), timedTool(time.Hour))

		if err != nil || res == nil {
			t.Errorf("got %v, %v", res, err)
		}
	})
}

func TestToolTimeoutDoesNotClaimACancellationAsItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Logger: logger, Default: time.Hour})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		_, err := m.OnCallTool(ctx, request("slow", ""), timedTool(time.Minute))

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want the request's own deadline error", err)
		}
		if errors.Is(err, fastmcp.ErrToolTimeout) {
			t.Error("the middleware answered with its timeout error")
		}
	})
}

func TestToolTimeoutPassesAToolsErrorOn(t *testing.T) {
	t.Parallel()
	logger, _ := newLogCapture()
	m := middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Logger: logger, Default: time.Hour})

	_, err := m.OnCallTool(t.Context(), request("x", ""), func(context.Context, *mcp.CallToolRequest) (mcp.Result, error) {
		return nil, errSecret
	})

	if !errors.Is(err, errSecret) {
		t.Errorf("got %v", err)
	}
}

func TestToolTimeoutEndsAToolThroughTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		s := fastmcp.New("timed", fastmcp.WithLogger(logger), fastmcp.WithMiddleware(
			middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Logger: logger, Tools: map[string]time.Duration{"slow": time.Second}}),
		))
		fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
			select {
			case <-time.After(time.Minute):
				return "done", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
		c := connectTo(t, s)

		_, err := c.CallTool(t.Context(), "slow", nil)

		// The client reports a tool error (isError) as an error with its
		// text, and a protocol error with a JSON-RPC code.
		if _, protocol := errors.AsType[*jsonrpc.Error](err); protocol || err == nil ||
			err.Error() != "Tool 'slow' execution timed out after 1.0s" {
			t.Errorf("got %v, want a tool error with the message the Timeout option sends", err)
		}
	})
}

func TestNewToolTimeoutMiddlewarePanicsOnANegativeTimeout(t *testing.T) {
	t.Parallel()
	tests := map[string]middleware.ToolTimeoutOptions{
		"default": {Default: -1},
		"tool":    {Tools: map[string]time.Duration{"a": -1}},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			middleware.NewToolTimeoutMiddleware(opts)
		})
	}
}
