package middleware

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// RetryOptions configures [RetryMiddleware]. The zero value retries up to
// three times, with delays of one, two, and four seconds, on the errors
// [IsTransient] accepts.
type RetryOptions struct {
	// MaxRetries is how many times to retry a failed request, so the
	// request runs at most MaxRetries+1 times. Zero means 3.
	MaxRetries int
	// BaseDelay is the wait before the first retry. Zero means one second.
	BaseDelay time.Duration
	// MaxDelay caps the wait before any retry. Zero means 60 seconds.
	MaxDelay time.Duration
	// BackoffMultiplier multiplies the wait for each further retry. Zero
	// means 2.
	BackoffMultiplier float64
	// Retry decides whether an error is worth another attempt. It sees
	// the error as the rest of the chain returned it, with
	// [errors.Is] and [errors.As] reaching what a handler returned. The
	// default is [IsTransient].
	Retry func(err error) bool
	// Logger receives a warning for each retry. The default is
	// [slog.Default].
	Logger *slog.Logger
	// ErrorDetails puts the full text of the error in the warning, as
	// for [LoggingOptions.ErrorDetails].
	ErrorDetails bool
}

// RetryMiddleware runs a failed request again, with exponential backoff,
// when its error is one worth retrying: a connection that dropped or a
// deadline that passed, by default. It is Python FastMCP's
// RetryMiddleware.
//
// A request that the client cancelled, or whose context ended, is not
// retried, and a wait ends when the context does.
//
// Retrying a tool call runs the tool again, so use it with tools that are
// safe to repeat.
type RetryMiddleware struct {
	fastmcp.BaseMiddleware
	opts   RetryOptions
	logger *slog.Logger
}

// NewRetryMiddleware returns a [RetryMiddleware] configured by opts. It
// panics when a field of opts is negative.
func NewRetryMiddleware(opts RetryOptions) *RetryMiddleware {
	if opts.MaxRetries < 0 || opts.BaseDelay < 0 || opts.MaxDelay < 0 || opts.BackoffMultiplier < 0 {
		panic("middleware: NewRetryMiddleware: MaxRetries, BaseDelay, MaxDelay, and BackoffMultiplier must not be negative")
	}
	if opts.MaxRetries == 0 {
		opts.MaxRetries = 3
	}
	if opts.BaseDelay == 0 {
		opts.BaseDelay = time.Second
	}
	if opts.MaxDelay == 0 {
		opts.MaxDelay = time.Minute
	}
	if opts.BackoffMultiplier == 0 {
		opts.BackoffMultiplier = 2
	}
	if opts.Retry == nil {
		opts.Retry = IsTransient
	}
	return &RetryMiddleware{opts: opts, logger: loggerOrDefault(opts.Logger)}
}

// OnRequest runs the rest of the chain, again after each retryable error.
func (m *RetryMiddleware) OnRequest(ctx context.Context, method string, req mcp.Request, next mcp.MethodHandler) (mcp.Result, error) {
	for attempt := 0; ; attempt++ {
		res, err := next(ctx, method, req)
		if err == nil || attempt == m.opts.MaxRetries || ctx.Err() != nil || !m.opts.Retry(err) {
			return res, err
		}
		delay := m.delay(attempt)
		m.logger.Log(ctx, slog.LevelWarn, fmt.Sprintf("Request %s failed (attempt %d/%d): %s. Retrying in %s...",
			method, attempt+1, m.opts.MaxRetries+1, loggable(ctx, err, m.opts.ErrorDetails), delay))
		if !sleep(ctx, delay) {
			return nil, err
		}
	}
}

// delay returns the wait after the given attempt, counting from zero.
func (m *RetryMiddleware) delay(attempt int) time.Duration {
	d := float64(m.opts.BaseDelay) * math.Pow(m.opts.BackoffMultiplier, float64(attempt))
	return time.Duration(min(d, float64(m.opts.MaxDelay)))
}

// sleep waits for d and reports whether it did, or false when ctx ended
// first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// IsTransient reports whether err is a timeout or a dropped or refused
// connection, which may not happen again. It is the default of
// [RetryOptions.Retry], and matches Python FastMCP's default of
// ConnectionError and TimeoutError. A network error that is not a timeout
// is not transient unless it wraps a connection error: a certificate
// failure, an unsupported URL scheme, and a redirect loop come back as
// network errors too (*url.Error is one), and trying them again changes
// nothing while a tool that sends a request would send it again. A tool
// call that ran past its timeout ([fastmcp.ErrToolTimeout]) is never
// transient, whatever else the error wraps: the handler may still be
// running, and a retry would start a second copy of it.
func IsTransient(err error) bool {
	if errors.Is(err, fastmcp.ErrToolTimeout) {
		return false
	}
	var network net.Error
	timedOut := errors.As(err, &network) && network.Timeout()
	return timedOut || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE)
}
