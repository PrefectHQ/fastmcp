package otel_test

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/middleware"
)

// timedServer returns a server recorded by r whose tool slow runs until
// its context ends, under ToolTimeoutMiddleware's limit d.
func timedServer(r recorder, d time.Duration) *fastmcp.Server {
	s := newServer(r, fastmcp.WithMiddleware(middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Default: d})))
	fastmcp.AddTool(s, "slow", func(ctx context.Context, _ struct{}) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	return s
}

// resultText returns the text of the result's first content block.
func resultText(res *mcp.CallToolResult) string {
	text, _ := res.Content[0].(*mcp.TextContent)
	return text.Text
}

// A tool that ToolTimeoutMiddleware stops fails the request's span, as
// one that the Timeout option stops does.
func TestAToolTheTimeoutMiddlewareStopsFailsTheSpan(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, timedServer(r, 20*time.Millisecond))
	res, err := c.Session().CallTool(t.Context(), &mcp.CallToolParams{Name: "slow"})
	if err != nil {
		t.Fatal(err)
	}

	span := r.named(t, "tools/call slow")

	if span.Status.Code != codes.Error || span.Status.Description != resultText(res) {
		t.Errorf("status = %v %q, want Error %q", span.Status.Code, span.Status.Description, resultText(res))
	}
	if got := attrs(span.Attributes)["error.type"]; got != "tool_error" {
		t.Errorf("error.type = %v, want tool_error", got)
	}
}

// The route runs on the middleware's goroutine and may finish as the
// request does; the race detector checks that they share nothing.
func TestATimedOutRouteSharesNoStateWithTheRequest(t *testing.T) {
	t.Parallel()
	r := newRecorder()
	c := fastmcptest.Connect(t, timedServer(r, time.Millisecond))
	for range 50 {
		if _, err := c.CallTool(t.Context(), "slow", nil); err == nil {
			t.Fatal("the call succeeded")
		}
	}
}
