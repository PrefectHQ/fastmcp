package middleware_test

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/middleware"
)

// Without a Logger, each middleware logs to slog.Default. These tests only
// build them, so the test run writes nothing.
func TestMiddlewareBuildWithoutALogger(t *testing.T) {
	t.Parallel()
	_ = middleware.NewLoggingMiddleware(middleware.LoggingOptions{})
	_ = middleware.NewStructuredLoggingMiddleware(middleware.LoggingOptions{})
	_ = middleware.NewTimingMiddleware(middleware.TimingOptions{})
	_ = middleware.NewDetailedTimingMiddleware(middleware.TimingOptions{})
	_ = middleware.NewErrorHandlingMiddleware(middleware.ErrorHandlingOptions{})
	_ = middleware.NewRetryMiddleware(middleware.RetryOptions{})
	_ = middleware.NewResponseLimitingMiddleware(middleware.ResponseLimitingOptions{})
	_ = middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{})
}
