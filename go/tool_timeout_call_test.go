package fastmcp_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// timesOutAfter is middleware that gives every tool call a timeout with
// [fastmcp.CallToolWithTimeout].
type timesOutAfter struct {
	fastmcp.BaseMiddleware
	d time.Duration
}

func (m timesOutAfter) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	return fastmcp.CallToolWithTimeout(ctx, req.Params.Name, m.d, func(limited context.Context) (mcp.Result, error) {
		return next(limited, req)
	})
}

func TestCallToolWithTimeoutSendsTheToolErrorTheOptionSends(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	s := fastmcp.New("timeouts")
	s.AddMiddleware(timesOutAfter{d: 50 * time.Millisecond})
	fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "too late"))

	res := callTool(t, connect(t, s), "slow", nil)

	want := `{"content":[{"type":"text","text":"Tool 'slow' execution timed out after 0.05s"}],"isError":true}`
	if got := resultJSON(t, res); got != want || !errors.Is(<-seen, context.DeadlineExceeded) {
		t.Fatalf("got %s, handler saw a different error", got)
	}
}

func TestCallToolWithTimeoutIsMaskedWithTheOtherErrors(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	s := fastmcp.New("timeouts", fastmcp.WithMaskErrorDetails())
	s.AddMiddleware(timesOutAfter{d: time.Millisecond})
	fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "x"))

	res := callTool(t, connect(t, s), "slow", nil)

	if want := `{"content":[{"type":"text","text":"Error calling tool 'slow'"}],"isError":true}`; resultJSON(t, res) != want {
		t.Fatalf("got %s", resultJSON(t, res))
	}
}

func TestCallToolWithTimeoutIsSeenAsAToolTimeoutNotADeadline(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	var got error
	s := fastmcp.New("timeouts")
	s.AddMiddleware(recordsToolError{got: &got})
	s.AddMiddleware(timesOutAfter{d: time.Millisecond})
	fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "x"))

	callTool(t, connect(t, s), "slow", nil)

	if !errors.Is(got, fastmcp.ErrToolTimeout) || errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("middleware saw %v", got)
	}
}

func TestCallToolWithTimeoutDropsWhatALateToolSends(t *testing.T) {
	t.Parallel()
	for _, behavior := range []string{"return", "panic"} {
		t.Run(behavior, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				finished := make(chan error, 1)
				// The tool has a longer limit of its own, so it is the
				// middleware that ends the call.
				s := lateServer(release, finished, behavior)
				s.AddMiddleware(timesOutAfter{d: 500 * time.Millisecond})
				c := rawTransports["memory"](t, s)
				c.send(t, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"stuck","arguments":{},"_meta":{`+
					`"progressToken":"p","io.modelcontextprotocol/logLevel":"debug",`+
					`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},`+
					`"io.modelcontextprotocol/clientInfo":{"name":"raw","version":"0"}}}}`))
				c.untilResponse(t, 1)

				close(release)
				pushErr := <-finished
				synctest.Wait()
				c.send(t, rawCall(2, "tools/list", map[string]any{}))
				msgs := messageKinds(t, c.untilResponse(t, 2))

				if !errors.Is(pushErr, push.ErrClosed) || !slices.Equal(msgs, []string{"response 2"}) {
					t.Fatalf("late push got %v, then messages %v", pushErr, msgs)
				}
			})
		})
	}
}

func TestCallToolWithTimeoutWithoutALimitCallsDirectly(t *testing.T) {
	t.Parallel()
	want := &mcp.CallToolResult{}

	got, err := fastmcp.CallToolWithTimeout(t.Context(), "x", 0, func(context.Context) (mcp.Result, error) { return want, nil })

	if got != want || err != nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestCallToolWithTimeoutOutsideARequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		call  func(context.Context) (mcp.Result, error)
		limit time.Duration
		want  string
	}{
		{"timeout", func(ctx context.Context) (mcp.Result, error) { <-ctx.Done(); return nil, ctx.Err() }, time.Millisecond, "Tool 'x' execution timed out after 0.001s"},
		{"panic", func(context.Context) (mcp.Result, error) { panic("boom") }, time.Hour, "fastmcp: the handler panicked: boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := fastmcp.CallToolWithTimeout(t.Context(), "x", tt.limit, tt.call)

			if err == nil || err.Error() != tt.want {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestCallToolWithTimeoutDoesNotHideTheCallersCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	go func() { <-started; cancel() }()

	_, err := fastmcp.CallToolWithTimeout(ctx, "x", time.Hour, func(ctx context.Context) (mcp.Result, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})

	if !errors.Is(err, context.Canceled) || errors.Is(err, fastmcp.ErrToolTimeout) {
		t.Fatalf("got %v", err)
	}
}
