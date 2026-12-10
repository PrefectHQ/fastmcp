package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// lineSink is an io.WriteCloser that records each Write and whether it
// was closed.
type lineSink struct {
	basicWriter
	closed bool
}

func (s *lineSink) Close() error {
	s.closed = true
	return nil
}

// callOn runs fn as the handler of one tools/call on the line writer l.
func callOn(l *push.LineWriter, fn func(context.Context) error) error {
	var err error
	_, _ = push.Scope(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		err = fn(ctx)
		return nil, nil
	})(push.WithLineWriter(context.Background(), l), "tools/call", nil)
	return err
}

func TestAPushOnALineWriterIsOneWholeLine(t *testing.T) {
	t.Parallel()
	sink := &lineSink{}
	l := push.NewLineWriter(sink, push.DefaultTimeout)

	// Params that hold newlines must not split the line.
	err := callOn(l, func(ctx context.Context) error {
		p, _ := push.From(ctx)
		return p.Notify(ctx, "notifications/test", json.RawMessage("{\n\"n\": 1\n}"))
	})

	want := `{"jsonrpc":"2.0","method":"notifications/test","params":{"n":1}}` + "\n"
	if err != nil || len(sink.writeList()) != 1 || sink.body() != want {
		t.Fatalf("err %v, writes %q", err, sink.writeList())
	}
}

func TestALineWriterPassesTheSDKsWritesThrough(t *testing.T) {
	t.Parallel()
	sink := &lineSink{}
	l := push.NewLineWriter(sink, push.DefaultTimeout)

	n, err := l.Write([]byte("{}\n"))
	closeErr := l.Close()

	if n != 3 || err != nil || closeErr != nil || sink.body() != "{}\n" || !sink.closed {
		t.Fatalf("wrote %d, %v; close %v; body %q, closed %v", n, err, closeErr, sink.body(), sink.closed)
	}
}

func TestALinePusherClosesWhenItsHandlerReturns(t *testing.T) {
	t.Parallel()
	sink := &lineSink{}
	l := push.NewLineWriter(sink, push.DefaultTimeout)

	var kept context.Context
	_ = callOn(l, func(ctx context.Context) error {
		kept = ctx
		return nil
	})
	err := notify(kept)

	if !errors.Is(err, push.ErrClosed) || sink.body() != "" {
		t.Fatalf("err %v, body %q", err, sink.body())
	}
}

func TestALinePushReturnsTheWriteError(t *testing.T) {
	t.Parallel()
	sink := &lineSink{}
	sink.failWrite = errors.New("broken pipe")
	l := push.NewLineWriter(sink, push.DefaultTimeout)

	err := callOn(l, notify)

	if !errors.Is(err, sink.failWrite) {
		t.Fatalf("err %v", err)
	}
}
