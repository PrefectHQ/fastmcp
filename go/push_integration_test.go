package fastmcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// pushServer has a tool, push, that pushes n notifications from its
// request before it returns, and a tool, block, that reports on started
// and then waits for its request's context to end.
func pushServer(started chan<- struct{}) *fastmcp.Server {
	s := fastmcp.New("push", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "push", func(ctx context.Context, args struct {
		N int `json:"n"`
	},
	) (string, error) {
		p, ok := push.From(ctx)
		if !ok {
			return "no pusher", nil
		}
		for i := range args.N {
			if err := p.Notify(ctx, "notifications/test", map[string]int{"n": i}); err != nil {
				return "", err
			}
		}
		return "pushed", nil
	})
	fastmcp.AddTool(s, "block", func(ctx context.Context, _ struct{}) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "late", nil
	})
	return s
}

// toolCall returns a 2026-07-28 tools/call of name with id and arguments.
func toolCall(id int, name string, args map[string]any) []byte {
	return rawCall(id, "tools/call", map[string]any{"name": name, "arguments": args})
}

// rawCall returns a 2026-07-28 JSON-RPC call of method with id and params.
func rawCall(id int, method string, params map[string]any) []byte {
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "raw", "version": "0"},
	}
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		panic(err)
	}
	return data
}

// messageKinds names each message: its method for a notification, and
// "response <id>" for a response.
func messageKinds(t *testing.T, msgs []string) []string {
	t.Helper()
	out := make([]string, len(msgs))
	for i, data := range msgs {
		msg, err := jsonrpc.DecodeMessage([]byte(data))
		if err != nil {
			t.Fatalf("decoding %q: %v", data, err)
		}
		switch m := msg.(type) {
		case *jsonrpc.Request:
			out[i] = m.Method
		case *jsonrpc.Response:
			out[i] = "response " + string(must(json.Marshal(m.ID.Raw())))
		}
	}
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// A rawConn sends a server JSON-RPC messages and reads what it writes back,
// one message at a time, over one of the port's transports.
type rawConn interface {
	send(t *testing.T, data []byte)
	// untilResponse returns the messages the server writes up to and
	// including the response with id.
	untilResponse(t *testing.T, id int) []string
}

// lineConn is a rawConn over stdio-style message lines.
type lineConn struct {
	w     io.Writer
	lines *bufio.Scanner
}

func (c lineConn) send(t *testing.T, data []byte) {
	t.Helper()
	if _, err := c.w.Write(append(data, '\n')); err != nil {
		t.Fatal(err)
	}
}

func (c lineConn) untilResponse(t *testing.T, id int) []string {
	t.Helper()
	var msgs []string
	want := "response " + string(must(json.Marshal(id)))
	for c.lines.Scan() {
		msgs = append(msgs, c.lines.Text())
		if messageKinds(t, msgs[len(msgs)-1:])[0] == want {
			break
		}
	}
	return msgs
}

// stdioConn runs s on a pair of pipes until the test ends.
func stdioConn(t *testing.T, s *fastmcp.Server) rawConn {
	t.Helper()
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Run(context.Background(), fastmcp.WithIO(serverIn, serverOut))
	}()
	t.Cleanup(func() {
		_ = clientOut.Close()
		_ = clientIn.Close()
		<-done
	})
	return lineConn{w: clientOut, lines: bufio.NewScanner(clientIn)}
}

// memoryConn connects to s in memory, and reads and writes the raw
// connection the transport returns.
func memoryConn(t *testing.T, s *fastmcp.Server) rawConn {
	t.Helper()
	conn, err := s.InMemory().Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return connConn{conn}
}

type connConn struct {
	conn interface {
		Read(context.Context) (jsonrpc.Message, error)
		Write(context.Context, jsonrpc.Message) error
	}
}

func (c connConn) send(t *testing.T, data []byte) {
	t.Helper()
	msg, err := jsonrpc.DecodeMessage(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.conn.Write(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
}

func (c connConn) untilResponse(t *testing.T, id int) []string {
	t.Helper()
	var msgs []string
	want := "response " + string(must(json.Marshal(id)))
	for {
		msg, err := c.conn.Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, string(must(jsonrpc.EncodeMessage(msg))))
		if messageKinds(t, msgs[len(msgs)-1:])[0] == want {
			return msgs
		}
	}
}

// httpConn posts each message to s's handler and reads the SSE body of
// the last one.
type httpConn struct {
	url  string
	body chan string
}

func httpRawConn(t *testing.T, s *fastmcp.Server) rawConn {
	t.Helper()
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	return &httpConn{url: web.URL, body: make(chan string, 1)}
}

func (c *httpConn) send(t *testing.T, data []byte) {
	t.Helper()
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", msg.Method)
	req.Header.Set("Mcp-Name", msg.Params.Name)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	c.body <- string(must(io.ReadAll(resp.Body)))
}

func (c *httpConn) untilResponse(t *testing.T, _ int) []string {
	t.Helper()
	var msgs []string
	for line := range strings.SplitSeq(<-c.body, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			msgs = append(msgs, data)
		}
	}
	return msgs
}

var rawTransports = map[string]func(*testing.T, *fastmcp.Server) rawConn{
	"memory": memoryConn,
	"stdio":  stdioConn,
	"http":   httpRawConn,
}

func TestAToolPushesNotificationsOnItsRequestsStreamOnEveryTransport(t *testing.T) {
	t.Parallel()
	for name, connect := range rawTransports {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := connect(t, pushServer(nil))

			c.send(t, toolCall(1, "push", map[string]any{"n": 2}))
			msgs := c.untilResponse(t, 1)

			want := []string{"notifications/test", "notifications/test", "response 1"}
			if got := messageKinds(t, msgs); !slices.Equal(got, want) || !strings.Contains(msgs[2], "pushed") {
				t.Fatalf("messages %q", msgs)
			}
		})
	}
}

// The port writes its pushes below go-sdk's connection, which keeps the
// connection go-sdk built, so a cancelled call still gets no response.
func TestACancelledCallGetsNoResponseOverStdioAndInMemory(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"memory", "stdio"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				started := make(chan struct{})
				c := rawTransports[name](t, pushServer(started))

				c.send(t, toolCall(1, "block", map[string]any{}))
				<-started
				c.send(t, []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`))
				// Every goroutine is idle once the cancelled call has
				// returned and go-sdk has written or dropped its response.
				synctest.Wait()
				c.send(t, rawCall(2, "tools/list", map[string]any{}))

				if got := messageKinds(t, c.untilResponse(t, 2)); !slices.Equal(got, []string{"response 2"}) {
					t.Fatalf("messages %v", got)
				}
			})
		})
	}
}

// stallServer has a tool, stall, that pushes to a client that is not
// reading until a push fails, and reports that failure on gaveUp.  Each
// new push starts while the one before it may still be writing, so once
// the client stops taking messages, one push blocks in its write and the
// next waits for the stream.  The client's reader can take messages off
// the transport before the test reads them (go-sdk's in-memory client
// decodes one ahead when encoding/json is the v1 implementation, and none
// under jsonv2), so the pushes that complete first are not counted.
func stallServer(gaveUp chan<- error, opts ...fastmcp.ServerOption) *fastmcp.Server {
	s := fastmcp.New("stall", append([]fastmcp.ServerOption{withTestStateKey(), quiet()}, opts...)...)
	fastmcp.AddTool(s, "stall", func(ctx context.Context, _ struct{}) (string, error) {
		p, _ := push.From(ctx)
		ended := make(chan error)
		pushN := func(n int) {
			go func() { ended <- p.Notify(ctx, "notifications/test", map[string]int{"n": n}) }()
		}
		pushN(0)
		for n := 1; ; n++ {
			pushN(n)
			if err := <-ended; err != nil {
				gaveUp <- err
				return "stalled", <-ended
			}
		}
	})
	return s
}

// A push waits for the stream at most the server's push timeout, so a
// client that stops reading cannot hold it forever.
func TestWithPushTimeoutBoundsAPushOverStdioAndInMemory(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"memory", "stdio"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gaveUp := make(chan error, 1)
				c := rawTransports[name](t, stallServer(gaveUp, fastmcp.WithPushTimeout(time.Second)))
				start := time.Now()

				c.send(t, toolCall(1, "stall", map[string]any{}))
				err := <-gaveUp
				took := time.Since(start)
				c.untilResponse(t, 1)

				if !errors.Is(err, os.ErrDeadlineExceeded) || took != time.Second {
					t.Fatalf("the waiting push ended with %v after %v", err, took)
				}
			})
		})
	}
}
