package push_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// call runs fn as the handler of one request named method, inside
// push.Scope, with the context the push handler gave the HTTP request,
// and returns what fn returns.
func call(r *http.Request, method string, fn func(context.Context) error) error {
	var err error
	_, _ = push.Scope(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		err = fn(ctx)
		return nil, nil
	})(r.Context(), method, nil)
	return err
}

// serve runs h behind the push handler, with w as the client's writer.
func serve(w http.ResponseWriter, h http.HandlerFunc) {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/mcp", nil)
	push.Handler(h, push.DefaultTimeout).ServeHTTP(w, r)
}

// notify pushes one notification from the request in ctx.
func notify(ctx context.Context) error {
	p, ok := push.From(ctx)
	if !ok {
		return errors.New("no pusher")
	}
	return p.Notify(ctx, "notifications/test", map[string]int{"n": 1})
}

const pushedEvent = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/test\",\"params\":{\"n\":1}}\n\n"

func TestAPushIsOneWholeSSEEventThenAFlush(t *testing.T) {
	t.Parallel()
	w := newFlushingWriter()

	var err error
	serve(w, func(_ http.ResponseWriter, r *http.Request) {
		err = call(r, "tools/call", notify)
	})

	if err != nil || strings.Join(w.writeList(), "|") != pushedEvent || w.flushCount() != 1 {
		t.Fatalf("err %v, writes %q, flushes %d", err, w.writeList(), w.flushCount())
	}
}

func TestAPushNeverTouchesTheHeaders(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	serve(w, func(sdk http.ResponseWriter, r *http.Request) {
		sdk.Header().Set("Content-Type", "text/event-stream")
		_ = call(r, "tools/call", notify)
	})

	if w.statusCode() != http.StatusOK || w.contentType() != "text/event-stream" {
		t.Fatalf("status %d, content type %q", w.statusCode(), w.contentType())
	}
}

func TestAPusherClosesWhenItsHandlerReturns(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	var kept context.Context
	var err error
	serve(w, func(_ http.ResponseWriter, r *http.Request) {
		_ = call(r, "tools/call", func(ctx context.Context) error {
			kept = ctx
			return nil
		})
		err = notify(kept)
	})

	if !errors.Is(err, push.ErrClosed) || w.body() != "" {
		t.Fatalf("err %v, body %q", err, w.body())
	}
}

// An error status the SDK sends after a push cannot change the status the
// push committed, so its body must reach the client as an SSE event.
func TestAnErrorStatusAfterAPushBecomesAnEvent(t *testing.T) {
	t.Parallel()
	cases := map[string]int{"400": http.StatusBadRequest, "404": http.StatusNotFound}
	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFlushingWriter()

			serve(w, func(sdk http.ResponseWriter, r *http.Request) {
				_ = call(r, "tools/call", notify)
				sdk.WriteHeader(code)
				_, _ = sdk.Write([]byte(`{"error":1}`))
			})

			want := pushedEvent + "event: message\ndata: {\"error\":1}\n\n"
			if w.statusCode() != http.StatusOK || w.body() != want || w.flushCount() != 2 {
				t.Fatalf("status %d, body %q, flushes %d", w.statusCode(), w.body(), w.flushCount())
			}
		})
	}
}

func TestAnErrorAfterAPushReturnsTheWriteError(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	var n int
	var err error
	serve(w, func(sdk http.ResponseWriter, r *http.Request) {
		_ = call(r, "tools/call", notify)
		w.mu.Lock()
		w.failWrite = os.ErrDeadlineExceeded
		w.mu.Unlock()
		sdk.WriteHeader(http.StatusBadRequest)
		n, err = sdk.Write([]byte(`{"error":1}`))
	})

	if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("wrote %d, %v", n, err)
	}
}

func TestAnErrorStatusWithoutAPushPassesThrough(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	serve(w, func(sdk http.ResponseWriter, _ *http.Request) {
		sdk.WriteHeader(http.StatusBadRequest)
		_, _ = sdk.Write([]byte(`{"error":1}`))
	})

	if w.statusCode() != http.StatusBadRequest || w.body() != `{"error":1}` {
		t.Fatalf("status %d, body %q", w.statusCode(), w.body())
	}
}

func TestASuccessStatusAfterAPushChangesNothing(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	serve(w, func(sdk http.ResponseWriter, r *http.Request) {
		_ = call(r, "tools/call", notify)
		sdk.WriteHeader(http.StatusOK)
		_, _ = sdk.Write([]byte("event: message\ndata: {}\n\n"))
	})

	if w.statusCode() != http.StatusOK || w.body() != pushedEvent+"event: message\ndata: {}\n\n" {
		t.Fatalf("status %d, body %q", w.statusCode(), w.body())
	}
}

// A push's write deadline is the push timeout, or the HTTP server's own
// WriteTimeout when that comes first, and afterward the server's deadline
// is back in place, so a push neither extends nor removes the limit on
// the response.
func TestAPushBoundsItsWriteAndKeepsTheServersDeadline(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		timeout, serverTimeout time.Duration
		want                   [2]time.Duration
	}{
		"no server timeout":      {push.DefaultTimeout, 0, [2]time.Duration{push.DefaultTimeout, 0}},
		"a later server timeout": {push.DefaultTimeout, time.Minute, [2]time.Duration{push.DefaultTimeout, time.Minute}},
		"an earlier server timeout": {
			push.DefaultTimeout, 3 * time.Second, [2]time.Duration{3 * time.Second, 3 * time.Second},
		},
		"a configured timeout": {2 * time.Second, 0, [2]time.Duration{2 * time.Second, 0}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newFlushingWriter()
				start := time.Now()

				serveOn(&http.Server{WriteTimeout: tc.serverTimeout, ReadHeaderTimeout: time.Second}, tc.timeout, w, func(_ http.ResponseWriter, r *http.Request) {
					_ = call(r, "tools/call", notify)
				})

				if got := w.deadlineList(); !slices.Equal(got, []time.Time{start.Add(tc.want[0]), after(start, tc.want[1])}) {
					t.Fatalf("deadlines %v from %v", got, start)
				}
			})
		})
	}
}

// after returns start plus d, or the zero time, which means no deadline,
// when d is 0.
func after(start time.Time, d time.Duration) time.Time {
	if d == 0 {
		return time.Time{}
	}
	return start.Add(d)
}

// serveOn runs h behind the push handler with the given push timeout, as
// srv serves it, with w as the client's writer.
func serveOn(srv *http.Server, timeout time.Duration, w http.ResponseWriter, h http.HandlerFunc) {
	ctx := context.WithValue(context.Background(), http.ServerContextKey, srv)
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", nil)
	push.Handler(h, timeout).ServeHTTP(w, r)
}

func TestAPushWorksWithoutFlushOrDeadlineSupport(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	var err error
	serve(w, func(_ http.ResponseWriter, r *http.Request) {
		err = call(r, "tools/call", notify)
	})

	if err != nil || w.body() != pushedEvent {
		t.Fatalf("err %v, body %q", err, w.body())
	}
}

// A push that fails may have written part of an event, so every later push
// on the stream fails with the same error instead of writing after it.
func TestAFailedPushEndsPushingOnTheStream(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*flushingWriter){
		"write": func(w *flushingWriter) { w.failWrite = os.ErrDeadlineExceeded },
		"flush": func(w *flushingWriter) { w.failFlush = os.ErrDeadlineExceeded },
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFlushingWriter()
			fail(w)

			var first, second error
			serve(w, func(_ http.ResponseWriter, r *http.Request) {
				_ = call(r, "tools/call", func(ctx context.Context) error {
					first = notify(ctx)
					w.mu.Lock()
					w.failWrite, w.failFlush = nil, nil
					w.mu.Unlock()
					second = notify(ctx)
					return nil
				})
			})

			if !errors.Is(first, os.ErrDeadlineExceeded) || !errors.Is(second, os.ErrDeadlineExceeded) || strings.Count(w.body(), "event:") > 1 {
				t.Fatalf("first %v, second %v, body %q", first, second, w.body())
			}
		})
	}
}

func TestTheSDKFlushesThroughTheWrapper(t *testing.T) {
	t.Parallel()
	w := newFlushingWriter()

	var flushErr error
	serve(w, func(sdk http.ResponseWriter, _ *http.Request) {
		flusher, _ := sdk.(http.Flusher)
		flusher.Flush()
		flushErr = http.NewResponseController(sdk).Flush()
	})

	if flushErr != nil || w.flushCount() != 2 {
		t.Fatalf("flush %v, flushes %d", flushErr, w.flushCount())
	}
}

func TestTheWrapperUnwrapsToTheClientsWriter(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	var inner http.ResponseWriter
	serve(w, func(sdk http.ResponseWriter, _ *http.Request) {
		unwrapper, _ := sdk.(interface{ Unwrap() http.ResponseWriter })
		inner = unwrapper.Unwrap()
	})

	if inner != w {
		t.Fatalf("unwrapped to %T", inner)
	}
}

func TestOnlyCallsGetAPusher(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		method string
		want   bool
	}{
		"call":         {"tools/call", true},
		"custom call":  {"events/stream", true},
		"notification": {"notifications/cancelled", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got bool
			serve(newBasicWriter(), func(_ http.ResponseWriter, r *http.Request) {
				_ = call(r, tc.method, func(ctx context.Context) error {
					_, got = push.From(ctx)
					return nil
				})
			})

			if got != tc.want {
				t.Fatalf("pusher %v", got)
			}
		})
	}
}

func TestNoPusherOutsideAStream(t *testing.T) {
	t.Parallel()
	cases := map[string]func() context.Context{
		"no scope": func() context.Context {
			var ctx context.Context
			serve(newBasicWriter(), func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })
			return ctx
		},
		"no stream": func() context.Context {
			var ctx context.Context
			_, _ = push.Scope(func(c context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				ctx = c
				return nil, nil
			})(context.Background(), "tools/call", nil)
			return ctx
		},
	}
	for name, ctx := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, ok := push.From(ctx()); ok {
				t.Fatal("found a pusher")
			}
		})
	}
}

func TestAPushWithParamsThatDoNotEncodeWritesNothing(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	var err error
	serve(w, func(_ http.ResponseWriter, r *http.Request) {
		err = call(r, "tools/call", func(ctx context.Context) error {
			p, _ := push.From(ctx)
			return p.Notify(ctx, "notifications/test", make(chan int))
		})
	})

	if err == nil || !strings.Contains(err.Error(), "notifications/test") || w.body() != "" {
		t.Fatalf("err %v, body %q", err, w.body())
	}
}
