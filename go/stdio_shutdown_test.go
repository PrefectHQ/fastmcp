package fastmcp_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// disconnect closes both of the client's pipes, as a client process that
// exits does.
func disconnect(_ context.CancelFunc, transport *mcp.IOTransport) {
	_, _ = transport.Writer.Close(), transport.Reader.Close()
}

func stop(cancel context.CancelFunc, _ *mcp.IOTransport) { cancel() }

// A handler that waits for its context would otherwise hold Run forever
// over stdio, because the SDK ends a stdio handler's context only when the
// reader reports the end of input, which Run holds back until every call
// is answered.
func TestRunCutsOffStdioHandlersAtTheShutdownTimeout(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		end  func(context.CancelFunc, *mcp.IOTransport)
	}{
		{"the client disconnects", disconnect},
		{"the context ends", stop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			s := fastmcp.New("stdio", withTestStateKey())
			started := make(chan struct{})
			addBlockingTool(s, started)
			in, out, transport := stdioPipes()
			done := runInBackground(ctx, s, fastmcp.WithIO(in, out), fastmcp.ShutdownTimeout(time.Nanosecond))
			cs := connectStdio(t, transport)
			go func() { _, _ = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "block"}) }()
			<-started

			tc.end(cancel, transport)

			if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// capturedConn is a transport that keeps the client's end of the
// connection it makes, so a test can drop it without the client session's
// orderly close, which waits for the calls in flight.
type capturedConn struct {
	mcp.Transport
	conn mcp.Connection
}

func (c *capturedConn) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := c.Transport.Connect(ctx)
	c.conn = conn
	return conn, err
}

func TestInMemoryDisconnectEndsTheHandlersContext(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("memory", withTestStateKey())
	started, ended := make(chan struct{}), make(chan struct{})
	fastmcp.AddTool(s, "block", func(ctx context.Context, _ struct{}) (string, error) {
		close(started)
		<-ctx.Done()
		close(ended)
		return "", nil
	})
	transport := &capturedConn{Transport: s.InMemory()}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil).
		Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "block"}) }()
	<-started

	_ = transport.conn.Close()

	<-ended
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}
