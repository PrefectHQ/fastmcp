package fastmcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// blocksUntilCancelled returns a handler that waits for its context to end
// and then returns what the test asks for.
func blocksUntilCancelled(seen chan<- error, result string) func(context.Context, noParams) (string, error) {
	return func(ctx context.Context, _ noParams) (string, error) {
		<-ctx.Done()
		seen <- ctx.Err()
		return result, nil
	}
}

func TestToolTimeoutCancelsTheHandlerAndSendsAToolError(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	s := fastmcp.New("timeouts")
	fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "too late"), fastmcp.Timeout(50*time.Millisecond))

	res := callTool(t, connect(t, s), "slow", nil)

	want := `{"content":[{"type":"text","text":"Tool 'slow' execution timed out after 0.05s"}],"isError":true}`
	if got := resultJSON(t, res); got != want || !errors.Is(<-seen, context.DeadlineExceeded) {
		t.Fatalf("got %s, handler saw a different error", got)
	}
}

func TestToolTimeoutMessageWritesSecondsLikePython(t *testing.T) {
	t.Parallel()
	tests := []struct {
		timeout time.Duration
		want    string
	}{
		{time.Second, "1.0s"},
		{1500 * time.Millisecond, "1.5s"},
		{2 * time.Millisecond, "0.002s"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			seen := make(chan error, 1)
			s := fastmcp.New("timeouts")
			fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "x"), fastmcp.Timeout(tt.timeout))

			res := callTool(t, connect(t, s), "slow", nil)

			if want := "Tool 'slow' execution timed out after " + tt.want; !strings.Contains(resultJSON(t, res), want) {
				t.Fatalf("got %s, want it to contain %q", resultJSON(t, res), want)
			}
		})
	}
}

func TestToolTimeoutMessageIsMaskedWithTheOtherErrors(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	s := fastmcp.New("timeouts", fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "x"), fastmcp.Timeout(time.Millisecond))

	res := callTool(t, connect(t, s), "slow", nil)

	if want := `{"content":[{"type":"text","text":"Error calling tool 'slow'"}],"isError":true}`; resultJSON(t, res) != want {
		t.Fatalf("got %s", resultJSON(t, res))
	}
}

func TestToolWithinItsTimeoutReturnsNormally(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("timeouts")
	fastmcp.AddTool(s, "quick", says[noParams]("done"), fastmcp.Timeout(time.Hour))

	res := callTool(t, connect(t, s), "quick", nil)

	if want := `{"content":[{"type":"text","text":"done"}],"structuredContent":{"result":"done"}}`; resultJSON(t, res) != want {
		t.Fatalf("got %s", resultJSON(t, res))
	}
}

// recordsToolError keeps the error a tool call returned to the middleware.
type recordsToolError struct {
	fastmcp.BaseMiddleware
	got *error
}

func (m recordsToolError) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	res, err := next(ctx, req)
	*m.got = err
	return res, err
}

func TestToolTimeoutIsSeenByMiddlewareAsAToolTimeoutNotADeadline(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	var got error
	s := fastmcp.New("timeouts")
	s.AddMiddleware(recordsToolError{got: &got})
	fastmcp.AddTool(s, "slow", blocksUntilCancelled(seen, "x"), fastmcp.Timeout(time.Millisecond))

	callTool(t, connect(t, s), "slow", nil)

	// A retry middleware treats a deadline as transient, and a timed-out
	// handler may still be running, so the error must not match one.
	if !errors.Is(got, fastmcp.ErrToolTimeout) || errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("middleware saw %v", got)
	}
}

func TestToolTimeoutDoesNotHideTheCallersCancellation(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("timeouts")
	started := make(chan struct{})
	fastmcp.AddTool(s, "wait", func(ctx context.Context, _ noParams) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}, fastmcp.Timeout(time.Hour))
	cs := connect(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "wait"})
		done <- err
	}()
	<-started
	cancel()

	if err := <-done; err == nil {
		t.Fatal("a cancelled call succeeded")
	}
}

func TestToolTimeoutOfZeroOrLessPanics(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, -time.Second} {
		got := panicMessage(func() {
			fastmcp.AddTool(fastmcp.New("timeouts"), "t", says[noParams]("x"), fastmcp.Timeout(d))
		})
		if want := `fastmcp: tool "t": timeout must be positive`; got != want {
			t.Fatalf("%v: got %q, want %q", d, got, want)
		}
	}
}

// lateServer has a tool, stuck, with a timeout that ignores its context: it
// waits for release, then sends everything a handler can send and returns
// what the test asks for. It reports on finished when it has returned or
// panicked.
func lateServer(release <-chan struct{}, finished chan<- error, behavior string) *fastmcp.Server {
	s := fastmcp.New("late", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "stuck", func(ctx context.Context, _ noParams) (string, error) {
		// A context that outlives the deadline's cancellation still holds
		// the request, so only the gate stops what is sent with it.
		kept := context.WithoutCancel(ctx)
		logger := fastmcp.Logger(kept)
		named := fastmcp.LoggerNamed(kept, "late")
		<-release
		var pushErr error
		defer func() { finished <- pushErr }()
		p, _ := push.From(ctx)
		pushErr = p.Notify(context.Background(), "notifications/test", map[string]int{"n": 1})
		fastmcp.Progress(kept, 1, 2, "late")
		logger.Info("late")
		named.Info("late")
		_ = fastmcp.SetState(ctx, "k", "v")
		if behavior == "panic" {
			panic("late panic")
		}
		return "late result", nil
	}, fastmcp.Timeout(time.Second))
	return s
}

func TestAToolThatIgnoresItsContextStillAnswersAtTheDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		finished := make(chan error, 1)
		c := rawTransports["memory"](t, lateServer(release, finished, "return"))
		start := time.Now()

		c.send(t, toolCall(5, "stuck", map[string]any{}))
		msgs := c.untilResponse(t, 5)

		if took := time.Since(start); took != time.Second {
			t.Fatalf("answered after %v", took)
		}
		if !strings.Contains(msgs[len(msgs)-1], "Tool 'stuck' execution timed out after 1.0s") {
			t.Fatalf("response %s", msgs[len(msgs)-1])
		}
		close(release)
	})
}

func TestALateHandlerCannotWriteToTheFinishedRequest(t *testing.T) {
	t.Parallel()
	for _, behavior := range []string{"return", "panic"} {
		t.Run(behavior, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				finished := make(chan error, 1)
				c := rawTransports["memory"](t, lateServer(release, finished, behavior))
				// The client asks for progress and for log records, so
				// a late send would reach it if nothing stopped it.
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

func TestAToolThatPanicsBeforeTheDeadlineIsAToolError(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("late", quiet())
	fastmcp.AddTool(s, "boom", func(context.Context, noParams) (string, error) { panic("boom") }, fastmcp.Timeout(time.Hour))

	res := callTool(t, connect(t, s), "boom", nil)

	if want := `{"content":[{"type":"text","text":"Error calling tool 'boom': fastmcp: the handler panicked: boom"}],"isError":true}`; resultJSON(t, res) != want {
		t.Fatalf("got %s", resultJSON(t, res))
	}
}

func TestATimedOutHandlerCannotReadResourcesAfterShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		readErr := make(chan error, 1)
		s := fastmcp.New("late", withTestStateKey(), quiet())
		fastmcp.AddResource(s, "app://config", func(context.Context) (string, error) { return "x", nil })
		fastmcp.AddTool(s, "stuck", func(ctx context.Context, _ noParams) (string, error) {
			kept := context.WithoutCancel(ctx)
			<-release
			_, err := fastmcp.ReadResource(kept, "app://config")
			readErr <- err
			return "", err
		}, fastmcp.Timeout(time.Second))
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		c := rawTransports["memory"](t, s)
		c.send(t, toolCall(5, "stuck", map[string]any{}))
		c.untilResponse(t, 5)

		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		close(release)

		if err := <-readErr; !errors.Is(err, fastmcp.ErrShutdown) {
			t.Fatalf("got %v", err)
		}
	})
}
