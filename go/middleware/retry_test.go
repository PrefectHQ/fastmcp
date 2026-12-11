package middleware_test

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// flaky returns a handler that fails with err the first failures times,
// and records when each attempt ran.
func flaky(failures int, err error, attempts *[]time.Duration) mcp.MethodHandler {
	start := time.Now()
	return func(context.Context, string, mcp.Request) (mcp.Result, error) {
		*attempts = append(*attempts, time.Since(start))
		if len(*attempts) <= failures {
			return nil, err
		}
		return &mcp.CallToolResult{}, nil
	}
}

func TestRetryWaitsLongerBeforeEachRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, logs := newLogCapture()
		m := middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger})
		var attempts []time.Duration

		res, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), flaky(3, timeoutError{}, &attempts))

		if err != nil || res == nil {
			t.Fatalf("got %v, %v", res, err)
		}
		want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second}
		if fmt.Sprint(attempts) != fmt.Sprint(want) {
			t.Errorf("attempts ran at %v, want %v", attempts, want)
		}
		if got := logs.messages()[0]; got != "Request tools/call failed (attempt 1/4): i/o timeout. Retrying in 1s..." {
			t.Errorf("first warning = %q", got)
		}
	})
}

func TestRetryGivesUpAfterMaxRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger, MaxRetries: 2})
		var attempts []time.Duration

		_, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), flaky(10, timeoutError{}, &attempts))

		if !errors.Is(err, timeoutError{}) || len(attempts) != 3 {
			t.Errorf("got %v after %d attempts, want the last error after 3", err, len(attempts))
		}
	})
}

func TestRetryCapsTheDelay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewRetryMiddleware(middleware.RetryOptions{
			Logger:            logger,
			MaxRetries:        3,
			BaseDelay:         time.Second,
			MaxDelay:          2 * time.Second,
			BackoffMultiplier: 10,
		})
		var attempts []time.Duration

		_, _ = m.OnRequest(t.Context(), "tools/call", request("x", ""), flaky(10, timeoutError{}, &attempts))

		want := []time.Duration{0, time.Second, 3 * time.Second, 5 * time.Second}
		if fmt.Sprint(attempts) != fmt.Sprint(want) {
			t.Errorf("attempts ran at %v, want %v", attempts, want)
		}
	})
}

func TestRetryOnlyRetriesWhatTheDefaultCallsTransient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		err   error
		tries int
	}{
		{"timeout", timeoutError{}, 2},
		{"wrapped deadline", fmt.Errorf("call: %w", context.DeadlineExceeded), 2},
		{"file deadline", os.ErrDeadlineExceeded, 2},
		{"connection reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, 2},
		{"bare reset", syscall.ECONNRESET, 2},
		{"refused", syscall.ECONNREFUSED, 2},
		{"aborted", syscall.ECONNABORTED, 2},
		{"broken pipe", syscall.EPIPE, 2},
		{"client timeout", &url.Error{Op: "Post", URL: "http://x", Err: timeoutError{}}, 2},
		{"client connection refused", &url.Error{Op: "Post", URL: "http://x", Err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}, 2},
		{"bad certificate", &url.Error{Op: "Post", URL: "https://x", Err: x509.UnknownAuthorityError{}}, 1},
		{"unsupported scheme", &url.Error{Op: "Get", URL: "ftp://x", Err: errors.New(`unsupported protocol scheme "ftp"`)}, 1},
		{"too many redirects", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("stopped after 10 redirects")}, 1},
		{"tls alert", &net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")}, 1},
		{"name not found", &net.DNSError{Err: "no such host", IsNotFound: true}, 1},
		{"tool timeout", fastmcp.ErrToolTimeout, 1},
		{"tool timeout that also wraps a deadline", errors.Join(fastmcp.ErrToolTimeout, context.DeadlineExceeded, timeoutError{}), 1},
		{"a plain error", errors.New("boom"), 1},
		{"end of input", io.EOF, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logger, _ := newLogCapture()
				m := middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger, MaxRetries: 1})
				var attempts []time.Duration

				_, _ = m.OnRequest(t.Context(), "tools/call", request("x", ""), flaky(1, tt.err, &attempts))

				if len(attempts) != tt.tries {
					t.Errorf("ran %d times, want %d", len(attempts), tt.tries)
				}
			})
		})
	}
}

func TestRetryUsesTheRetryFunction(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewRetryMiddleware(middleware.RetryOptions{
			Logger: logger,
			Retry:  func(err error) bool { return errors.Is(err, errSecret) },
		})
		var attempts []time.Duration

		_, err := m.OnRequest(t.Context(), "tools/call", request("x", ""), flaky(1, errSecret, &attempts))

		if err != nil || len(attempts) != 2 {
			t.Errorf("got %v after %d attempts, want success after 2", err, len(attempts))
		}
	})
}

func TestRetryDoesNotRetryOnceTheRequestIsOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger})
		ctx, cancel := context.WithCancel(t.Context())
		var runs atomic.Int32
		next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
			runs.Add(1)
			cancel()
			return nil, timeoutError{}
		}

		_, err := m.OnRequest(ctx, "tools/call", request("x", ""), next)

		if !errors.Is(err, timeoutError{}) || runs.Load() != 1 {
			t.Errorf("got %v after %d runs, want the error after 1", err, runs.Load())
		}
	})
}

func TestRetryStopsWaitingWhenTheRequestEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		m := middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger})
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		var attempts []time.Duration

		_, err := m.OnRequest(ctx, "tools/call", request("x", ""), flaky(10, timeoutError{}, &attempts))

		if !errors.Is(err, timeoutError{}) || len(attempts) != 1 {
			t.Errorf("got %v after %d attempts, want the error after 1", err, len(attempts))
		}
	})
}

func TestRetryHidesErrorDetailsFromItsWarningsUnlessAsked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		masked  bool
		details bool
		want    string
	}{
		{"hidden", true, false, "(*errors.errorString; details hidden)"},
		{"asked for", true, true, "hunter2"},
		{"server does not mask", false, false, "hunter2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logger, logs := newLogCapture()
				m := middleware.NewRetryMiddleware(middleware.RetryOptions{
					Logger:       logger,
					MaxRetries:   1,
					Retry:        func(error) bool { return true },
					ErrorDetails: tt.details,
				})
				var attempts []time.Duration

				ctx := t.Context()
				if tt.masked {
					ctx = maskedContext(t)
				}

				_, _ = m.OnRequest(ctx, "tools/call", request("x", ""), flaky(1, errSecret, &attempts))

				if got := logs.text(); !strings.Contains(got, tt.want) {
					t.Errorf("warning = %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestRetryRetriesAFailedToolThroughTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		var calls atomic.Int32
		s := fastmcp.New("retried", fastmcp.WithLogger(logger), fastmcp.WithMiddleware(
			middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger}),
		))
		fastmcp.AddTool(s, "unreliable", func(context.Context, struct{}) (string, error) {
			if calls.Add(1) == 1 {
				return "", fmt.Errorf("fetch: %w", timeoutError{})
			}
			return "ok", nil
		})
		c := connectTo(t, s)

		res, err := c.CallTool(t.Context(), "unreliable", nil)

		if err != nil || calls.Load() != 2 {
			t.Fatalf("got %v after %d calls, want success after 2", err, calls.Load())
		}
		if got := firstText(res); got != "ok" {
			t.Errorf("result = %q", got)
		}
	})
}

func TestNewRetryMiddlewarePanicsOnNegativeSettings(t *testing.T) {
	t.Parallel()
	tests := map[string]middleware.RetryOptions{
		"retries":    {MaxRetries: -1},
		"base delay": {BaseDelay: -1},
		"max delay":  {MaxDelay: -1},
		"multiplier": {BackoffMultiplier: -1},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			middleware.NewRetryMiddleware(opts)
		})
	}
}

func TestRetryDoesNotRunAToolThatTimedOutAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		logger, _ := newLogCapture()
		var started atomic.Int32
		release := make(chan struct{})
		s := fastmcp.New("retried", fastmcp.WithLogger(logger), fastmcp.WithMiddleware(
			middleware.NewRetryMiddleware(middleware.RetryOptions{Logger: logger}),
		))
		fastmcp.AddTool(s, "charge", func(context.Context, struct{}) (string, error) {
			started.Add(1)
			<-release // ignores its context, like a blocking call to another service
			return "charged", nil
		}, fastmcp.Timeout(time.Second))
		c := connectTo(t, s)

		_, err := c.CallTool(t.Context(), "charge", nil)
		close(release)

		if err == nil || started.Load() != 1 {
			t.Errorf("err = %v, handler started %d times, want an error and one start", err, started.Load())
		}
	})
}
