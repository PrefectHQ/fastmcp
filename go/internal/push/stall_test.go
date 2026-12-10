package push_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// stallingWriter is a basicWriter whose Write, once stalled, blocks until
// release closes, as a write does to a client that stopped reading.
type stallingWriter struct {
	*basicWriter
	entered, release chan struct{}
}

func newStallingWriter() *stallingWriter {
	return &stallingWriter{basicWriter: newBasicWriter(), entered: make(chan struct{}), release: make(chan struct{})}
}

func (w *stallingWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return w.basicWriter.Write(p)
}

func (w *stallingWriter) Close() error { return nil }

// waits are the ways a push queued behind a stalled write gives up: its
// context ends first, or the push timeout passes first. Each runs in a
// synctest bubble, where the push timeout is 10 s of fake time.
var waits = map[string]struct {
	ctx  func() (context.Context, context.CancelFunc)
	want error
}{
	"context ends": {
		func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), time.Second)
		},
		context.DeadlineExceeded,
	},
	"context cancelled before": {
		func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		},
		context.Canceled,
	},
	"push timeout passes": {
		func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
		os.ErrDeadlineExceeded,
	},
}

// notifyWithin pushes from the request in ctx with a context from
// newCtx, and returns the error and how long the push took.
func notifyWithin(ctx context.Context, newCtx func() (context.Context, context.CancelFunc)) (time.Duration, error) {
	p, _ := push.From(ctx)
	pushCtx, cancel := newCtx()
	defer cancel()
	start := time.Now()
	err := p.Notify(pushCtx, "notifications/test", map[string]int{"n": 1})
	return time.Since(start), err
}

func TestAPushQueuedBehindAStalledHTTPWriteGivesUp(t *testing.T) {
	t.Parallel()
	for name, tc := range waits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newStallingWriter()

				var took time.Duration
				var err error
				serve(w, func(sdk http.ResponseWriter, r *http.Request) {
					go func() { _, _ = sdk.Write([]byte(":\n\n")) }()
					<-w.entered
					// Closing the pusher when the handler returns waits for
					// the stalled write, so release it first.
					_ = call(r, "tools/call", func(ctx context.Context) error {
						took, err = notifyWithin(ctx, tc.ctx)
						close(w.release)
						return nil
					})
				})

				if !errors.Is(err, tc.want) || took > push.DefaultTimeout || w.body() != ":\n\n" {
					t.Fatalf("err %v after %v; body %q", err, took, w.body())
				}
			})
		})
	}
}

func TestAPushQueuedBehindAStalledLineWriteGivesUp(t *testing.T) {
	t.Parallel()
	for name, tc := range waits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				sink := newStallingWriter()
				l := push.NewLineWriter(sink, push.DefaultTimeout)
				go func() { _, _ = l.Write([]byte("{}\n")) }()
				<-sink.entered

				var took time.Duration
				err := callOn(l, func(ctx context.Context) error {
					var err error
					took, err = notifyWithin(ctx, tc.ctx)
					close(sink.release)
					return err
				})
				synctest.Wait()

				if !errors.Is(err, tc.want) || took > push.DefaultTimeout || sink.body() != "{}\n" {
					t.Fatalf("err %v after %v; body %q", err, took, sink.body())
				}
			})
		})
	}
}

// Once go-sdk's handler has returned, the response writer is finished, so
// a pusher still open, such as one whose handler outlived a client that
// went away, is refused instead of writing to it.
func TestAPushAfterTheHTTPHandlerReturnsIsRefused(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()
	served := make(chan struct{})
	pushed := make(chan error)

	serve(w, func(_ http.ResponseWriter, r *http.Request) {
		go func() {
			_ = call(r, "tools/call", func(ctx context.Context) error {
				<-served
				pushed <- notify(ctx)
				return nil
			})
		}()
	})
	close(served)

	if err := <-pushed; !errors.Is(err, push.ErrClosed) || w.body() != "" {
		t.Fatalf("err %v, body %q", err, w.body())
	}
}
