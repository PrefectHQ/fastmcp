package push_test

import (
	"context"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// The tests in this file pin the go-sdk behavior that stdio and in-memory
// push rely on. When one fails after a go-sdk upgrade, read the package
// comment before changing the test.

// lineRecorder is the client's end of a server's output: it passes each
// Write to the test on lines.
type lineRecorder struct{ lines chan string }

func newLineRecorder() *lineRecorder { return &lineRecorder{lines: make(chan string, 4096)} }

func (r *lineRecorder) Write(p []byte) (int, error) {
	r.lines <- string(p)
	return len(p), nil
}

func (r *lineRecorder) Close() error { return nil }

// ioServer connects s over mcp.IOTransport, as the port's stdio and
// in-memory transports do: its output goes through a LineWriter to out,
// which is also the stream in the connection's context. It returns the
// writer for the client's messages, and closes the session when the test
// ends.
func ioServer(t *testing.T, s *mcp.Server, out io.WriteCloser) io.Writer {
	t.Helper()
	in, client := io.Pipe()
	lines := push.NewLineWriter(out, push.DefaultTimeout)
	ss, err := s.Connect(push.WithLineWriter(context.Background(), lines), &mcp.IOTransport{Reader: in, Writer: lines}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ss.Close()
		_ = ss.Wait()
	})
	return client
}

// send writes one message line to the server.
func send(t *testing.T, w io.Writer, data []byte) {
	t.Helper()
	if _, err := w.Write(append(data, '\n')); err != nil {
		t.Fatal(err)
	}
}

// readUntilResponse returns each Write the server made, up to and
// including the response with id.
func readUntilResponse(t *testing.T, r *lineRecorder, id int64) []string {
	t.Helper()
	want, _ := jsonrpc.MakeID(float64(id))
	var writes []string
	for line := range r.lines {
		writes = append(writes, line)
		if resp, ok := decode(t, line).(*jsonrpc.Response); ok && resp.ID == want {
			return writes
		}
	}
	return writes
}

// Pushes are whole lines between the SDK's writes only because the SDK
// writes each message as one line in one Write.
func TestSDKWritesEachMessageAsOneLineInOneWrite(t *testing.T) {
	t.Parallel()
	out := newLineRecorder()
	s := newSDKServer(t, func(ctx context.Context, ss *mcp.ServerSession, p *pushParams) (*pushResult, error) {
		_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: "t", Progress: 1})
		return pushN(ctx, ss, p)
	})
	client := ioServer(t, s, out)

	send(t, client, callBody(1, map[string]any{"pushes": 2}))
	writes := readUntilResponse(t, out, 1)

	for _, w := range writes {
		if strings.Count(w, "\n") != 1 || !strings.HasSuffix(w, "\n") {
			t.Fatalf("write %q is not one line", w)
		}
	}
	got := kinds(t, writes)
	want := []string{"notifications/progress", "notifications/test", "notifications/test", "response"}
	if !slices.Equal(got, want) {
		t.Fatalf("messages %v", got)
	}
}

// The pusher reaches the handler only because the handler's context
// derives from the context the server was connected with.
func TestSDKGivesTheHandlerTheConnectionsContext(t *testing.T) {
	t.Parallel()
	out := newLineRecorder()
	var found bool
	s := newSDKServer(t, func(ctx context.Context, _ *mcp.ServerSession, _ *pushParams) (*pushResult, error) {
		_, found = push.From(ctx)
		return &pushResult{}, nil
	})
	client := ioServer(t, s, out)

	send(t, client, callBody(1, map[string]any{}))
	readUntilResponse(t, out, 1)

	if !found {
		t.Fatal("the handler's context has no pusher")
	}
}

// Under 2026-07-28 a cancelled call gets no response. The SDK's own
// connection drops it only once the SDK has told it the protocol version
// through an unexported method, which is why the port wraps the writer
// under mcp.IOTransport and never the connection.
func TestSDKDropsTheResponseToACancelledCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := newLineRecorder()
		started := make(chan struct{})
		s := newSDKServer(t, func(ctx context.Context, _ *mcp.ServerSession, p *pushParams) (*pushResult, error) {
			if p.Pushes == 0 {
				return &pushResult{}, nil
			}
			close(started)
			<-ctx.Done()
			return &pushResult{Pushed: -1}, nil
		})
		client := ioServer(t, s, out)

		send(t, client, callBody(1, map[string]any{"pushes": 1}))
		<-started
		send(t, client, []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`))
		// Every goroutine is idle once the cancelled call has returned and
		// the SDK has written or dropped its response.
		synctest.Wait()
		send(t, client, callBody(2, map[string]any{}))
		writes := readUntilResponse(t, out, 2)

		if !slices.Equal(kinds(t, writes), []string{"response"}) {
			t.Fatalf("the server wrote %q", writes)
		}
	})
}

// tap is a client's reader that keeps a copy of what it reads.
type tap struct {
	io.Reader
	io.Closer
	copy *lockedBuffer
}

func newTap(rc io.ReadCloser) *tap {
	b := &lockedBuffer{}
	return &tap{Reader: io.TeeReader(rc, b), Closer: rc, copy: b}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// pushFromWorkers is a handler that pushes p.Pushes notifications from
// each of 8 goroutines while it sends 100 progress notifications itself.
func pushFromWorkers(ctx context.Context, ss *mcp.ServerSession, p *pushParams) (*pushResult, error) {
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := pushN(ctx, ss, p)
			errs <- err
		})
	}
	for i := range 100 {
		_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: "t", Progress: float64(i)})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return &pushResult{Pushed: 8 * p.Pushes}, nil
}

// Pushes from many goroutines interleave with the SDK's own notifications
// line by line, and a go-sdk client skips the notifications it does not
// know and still gets its result.
func TestPushesInterleaveWithTheSDKsLines(t *testing.T) {
	t.Parallel()
	serverEnd, clientEnd := net.Pipe()
	lines := push.NewLineWriter(serverEnd, push.DefaultTimeout)
	ss, err := newSDKServer(t, pushFromWorkers).Connect(push.WithLineWriter(context.Background(), lines),
		&mcp.IOTransport{Reader: serverEnd, Writer: lines}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	c := mcp.NewClient(&mcp.Implementation{Name: "contract", Version: "0"}, nil)
	if err = mcp.AddSendingCustomMethod[*pushParams, *pushResult](c, testMethod); err != nil {
		t.Fatal(err)
	}
	read := newTap(clientEnd)
	cs, err := c.Connect(t.Context(), &mcp.IOTransport{Reader: read, Writer: clientEnd}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := mcp.CallCustomMethod[*pushParams, *pushResult](t.Context(), cs, testMethod, &pushParams{Pushes: 50})

	if err != nil || res.Pushed != 400 {
		t.Fatalf("result %+v, %v", res, err)
	}
	counts := map[string]int{}
	for _, kind := range kinds(t, strings.Split(strings.TrimSuffix(read.copy.String(), "\n"), "\n")) {
		counts[kind]++
	}
	if counts["notifications/test"] != 400 || counts["notifications/progress"] != 100 {
		t.Fatalf("messages %v", counts)
	}
}
