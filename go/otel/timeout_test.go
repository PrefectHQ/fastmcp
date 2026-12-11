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

// slowTool waits until its context ends.
func slowTool(ctx context.Context, _ struct{}) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// timedServer returns a server recorded by r whose tool slow runs until
// its context ends, under ToolTimeoutMiddleware's limit d and then the
// inner middleware.
func timedServer(r recorder, d time.Duration, inner ...fastmcp.Middleware) *fastmcp.Server {
	mw := append([]fastmcp.Middleware{middleware.NewToolTimeoutMiddleware(middleware.ToolTimeoutOptions{Default: d})}, inner...)
	s := newServer(r, fastmcp.WithMiddleware(mw...))
	fastmcp.AddTool(s, "slow", slowTool)
	return s
}

// resultText returns the text of the result's first content block.
func resultText(res *mcp.CallToolResult) string {
	text, _ := res.Content[0].(*mcp.TextContent)
	return text.Text
}

// holdUntil is middleware that holds each tool call until release closes.
// Inside ToolTimeoutMiddleware, it keeps the call from reaching the route
// until the timeout has answered it.
type holdUntil struct {
	fastmcp.BaseMiddleware
	release <-chan struct{}
}

func (h holdUntil) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	<-h.release
	return next(ctx, req)
}

// A tool call that times out fails the request's span, which is named
// after the tool. The Timeout option runs inside the route, so the route
// has named the span by then. ToolTimeoutMiddleware runs the rest of the
// chain on a goroutine of its own, so the call may reach the route only
// after the timeout has answered; holdUntil makes it.
func TestAToolThatTimesOutFailsTheSpan(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		server func(recorder, <-chan struct{}) *fastmcp.Server
	}{
		{"the Timeout option", func(r recorder, _ <-chan struct{}) *fastmcp.Server {
			s := newServer(r)
			fastmcp.AddTool(s, "slow", slowTool, fastmcp.Timeout(time.Millisecond))
			return s
		}},
		{"ToolTimeoutMiddleware before the route", func(r recorder, release <-chan struct{}) *fastmcp.Server {
			return timedServer(r, time.Millisecond, holdUntil{release: release})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, release := newRecorder(), make(chan struct{})
			c := fastmcptest.Connect(t, tc.server(r, release))
			res, err := c.Session().CallTool(t.Context(), &mcp.CallToolParams{Name: "slow"})
			close(release)
			if err != nil {
				t.Fatal(err)
			}

			span := r.named(t, "tools/call slow")

			if span.Status.Code != codes.Error || span.Status.Description != resultText(res) {
				t.Errorf("status = %v %q, want Error %q", span.Status.Code, span.Status.Description, resultText(res))
			}
			if got := attrs(span.Attributes); got["error.type"] != "tool_error" || got["gen_ai.tool.name"] != "slow" {
				t.Errorf("attributes = %v, want error.type tool_error and the tool's name", got)
			}
		})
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
