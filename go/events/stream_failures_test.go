package events_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/events"
)

// postEvents posts method with params to url over Streamable HTTP, with
// header, and returns the response, which the caller closes.
func postEvents(t *testing.T, url, method, params string, header http.Header) *http.Response {
	t.Helper()
	req := eventsRequest(t.Context(), url, method, params, header)
	// A client request names its target by its URL alone.
	req.RequestURI = ""
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// eventsRequest returns a Streamable HTTP POST of method with params to
// url, with header.
func eventsRequest(ctx context.Context, url, method, params string, header http.Header) *http.Request {
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}},` + params + `}}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", method)
	for k, v := range header {
		req.Header[k] = v
	}
	return req
}

func TestAPollOrStreamWithMismatchedHeadersIsRefusedWith400(t *testing.T) {
	t.Parallel()
	s, _ := newBuildServer()
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	cases := map[string]struct {
		method string
		header http.Header
	}{
		"poll, other name": {"events/poll", http.Header{"Mcp-Name": {"deploy"}, "Mcp-Param-Repo": {"api"}}},
		"poll, other repo": {"events/poll", http.Header{"Mcp-Name": {"build.finished"}, "Mcp-Param-Repo": {"web"}}},
		"stream, no name":  {"events/stream", http.Header{"Mcp-Param-Repo": {"api"}}},
		"stream, no repo":  {"events/stream", http.Header{"Mcp-Name": {"build.finished"}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := postEvents(t, web.URL, c.method, `"name":"build.finished","arguments":{"repo":"api"}`, c.header)
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "-32020") {
				t.Fatalf("status %d, body %s", resp.StatusCode, body)
			}
		})
	}
}

func TestAStreamOfAnUnknownEventIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := deployServer()

	got := dial(t, s).call("events/stream", map[string]any{"name": "nope"})

	if got.err == nil || got.err.Code != events.CodeNotFound {
		t.Fatalf("events/stream = %+v, want -32023", got.err)
	}
}

func TestAStreamOverATransportThatCannotPushIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := deployServer()
	clientEnd, serverEnd := mcp.NewInMemoryTransports()
	ss, err := s.MCP().Connect(t.Context(), serverEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	c := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	if err = mcp.AddSendingCustomMethod[*rawParams, *rawResult](c, "events/stream"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), clientEnd, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	_, err = mcp.CallCustomMethod[*rawParams, *rawResult](t.Context(), cs, "events/stream", &rawParams{Name: "deploy"})

	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != events.CodeUnsupported {
		t.Fatalf("events/stream = %v, want -32026", err)
	}
}

type rawParams struct {
	mcp.ParamsBase
	Name string `json:"name"`
}

type rawResult struct{ mcp.ResultBase }

// big is an event payload of a size the test chooses.
type big struct {
	Blob string `json:"blob"`
}

// stalledWriter is the response writer of a client that has stopped
// reading. It takes the first room bytes, as the connection's buffers
// would, and then each write waits for the write deadline, as a socket's
// does, and fails with os.ErrDeadlineExceeded; without a deadline, it
// waits until gone is closed. It stands in for a real connection because
// how much a real one holds, and how its writes fail once the client
// stops reading, differ from one OS to another.
type stalledWriter struct {
	header   http.Header
	room     int
	deadline time.Time
	gone     <-chan struct{}
}

func (w *stalledWriter) Header() http.Header { return w.header }

func (*stalledWriter) WriteHeader(int) {}

func (*stalledWriter) FlushError() error { return nil }

func (w *stalledWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *stalledWriter) Write(p []byte) (int, error) {
	if len(p) <= w.room {
		w.room -= len(p)
		return len(p), nil
	}
	n := w.room
	w.room = 0
	var timeout <-chan time.Time
	if !w.deadline.IsZero() {
		timeout = time.After(time.Until(w.deadline))
	}
	select {
	case <-timeout:
		return n, os.ErrDeadlineExceeded
	case <-w.gone:
		return n, net.ErrClosed
	}
}

// streamToStalledClient serves x with a push timeout of 50ms, opens an
// events/stream of name with params from a client that stops reading
// after the first MiB, and returns the error the stream ends with. It
// runs in a synctest bubble, so the push timeout and the heartbeats pass
// without waiting.
func streamToStalledClient(t *testing.T, x *events.Extension, name, params string) error {
	t.Helper()
	s := fastmcp.New("ops", fastmcp.WithExtension(x), fastmcp.WithPushTimeout(50*time.Millisecond))
	ended := make(chan error, 1)
	s.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if method == "events/stream" {
				ended <- err
			}
			return res, err
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	w := &stalledWriter{header: http.Header{}, room: 1 << 20, gone: ctx.Done()}
	served := make(chan struct{})
	go func() {
		defer close(served)
		s.Handler().ServeHTTP(w, eventsRequest(ctx, "http://127.0.0.1/", "events/stream", params, http.Header{"Mcp-Name": {name}}))
	}()
	err := <-ended
	cancel()
	<-served
	return err
}

func TestAStreamToAClientThatStopsReadingEndsAtThePushTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New()
		blobs := events.Define[big](x, "blob")
		start, err := x.Log().Head(t.Context(), "blob")
		if err != nil {
			t.Fatal(err)
		}
		payload := big{strings.Repeat("x", 4<<10)}
		// More than the client takes before it stops reading, and more
		// than one batch, so the stream finds the failed push while it
		// still has events to send.
		for range 1000 {
			if err = blobs.Emit(t.Context(), payload); err != nil {
				t.Fatal(err)
			}
		}

		err = streamToStalledClient(t, x, "blob", `"name":"blob","cursor":"`+start+`"`)

		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the stream ended with %v, want the push timeout", err)
		}
	})
}

func TestAQuietStreamToAClientThatStopsReadingEndsAtThePushTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		x := events.New()
		// The reader's second batch has no events and a cursor of 4 MiB,
		// and asks for the next poll in an hour, so only heartbeats
		// follow, each carrying that cursor, more than the client takes.
		var reads atomic.Int64
		events.Define[big](x, "blob").SetReader(func(context.Context, events.Poll) (events.Batch[big], error) {
			if reads.Add(1) == 1 {
				return events.Batch[big]{Cursor: "c1", NextPoll: time.Millisecond}, nil
			}
			return events.Batch[big]{Cursor: strings.Repeat("c", 4<<20), NextPoll: time.Hour}, nil
		})

		err := streamToStalledClient(t, x, "blob", `"name":"blob","cursor":"c0","heartbeatMs":1000`)

		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the stream ended with %v, want the push timeout", err)
		}
	})
}

// waitFailingLog is a memory log whose waits fail.
type waitFailingLog struct{ *events.MemoryLog }

func (waitFailingLog) Wait(context.Context, string, string) error {
	return errors.New("log unreachable")
}

// readFailingLog is a memory log whose reads fail.
type readFailingLog struct{ *events.MemoryLog }

func (readFailingLog) Read(context.Context, string, string, int) (events.LogRead, error) {
	return events.LogRead{}, errors.New("log unreachable")
}

func TestAStreamFailsWhenItsLogCannotWait(t *testing.T) {
	t.Parallel()
	s, _ := deployServer(events.WithLog(waitFailingLog{events.NewMemoryLog(10)}), events.WithLogger(discard))
	w := dial(t, s)
	w.send("events/stream", map[string]any{"name": "deploy"})
	w.frame("active")

	if got := w.read(); got.err == nil || got.err.Code != jsonrpc.CodeInternalError {
		t.Fatalf("the stream ended with %+v, want an internal error", got)
	}
}

func TestAPollFailsWhenItsLogCannotRead(t *testing.T) {
	t.Parallel()
	s, _ := deployServer(events.WithLog(readFailingLog{events.NewMemoryLog(10)}), events.WithLogger(discard))

	got := dial(t, s).call("events/poll", map[string]any{"name": "deploy", "cursor": "c"})

	if got.err == nil || got.err.Code != jsonrpc.CodeInternalError {
		t.Fatalf("poll = %+v, want an internal error", got)
	}
}

func TestAReaderGetsTheMaxAgeAndAFilterThatCannotEncodeFailsThePoll(t *testing.T) {
	t.Parallel()
	x := events.New(events.WithLogger(discard))
	var asked time.Duration
	measures := events.DefineFiltered(x, "measure", func(_ context.Context, m measured, _ struct{}) (measured, bool, error) {
		m.Value = math.NaN()
		return m, true, nil
	})
	measures.SetReader(func(_ context.Context, p events.Poll) (events.Batch[measured], error) {
		asked = p.MaxAge
		return events.Batch[measured]{Events: []events.Event[measured]{{Data: measured{0}}}}, nil
	})
	s := fastmcp.New("ops", fastmcp.WithExtension(x))

	got := dial(t, s).call("events/poll", map[string]any{"name": "measure", "cursor": "c", "maxAgeMs": 1500})

	if asked != 1500*time.Millisecond || got.err == nil || got.err.Code != jsonrpc.CodeInternalError {
		t.Fatalf("the reader got max age %v; poll = %+v", asked, got.err)
	}
}

func TestAReaderThatIgnoresMaxEventsHasItsBatchCut(t *testing.T) {
	t.Parallel()
	x := events.New(events.WithLogger(discard))
	events.Define[deployed](x, "deploy").SetReader(func(context.Context, events.Poll) (events.Batch[deployed], error) {
		return events.Batch[deployed]{Cursor: "c3", Events: []events.Event[deployed]{
			{ID: "1", Data: deployed{"api"}}, {ID: "2", Data: deployed{"web"}}, {ID: "3", Data: deployed{"db"}},
		}}, nil
	})
	s := fastmcp.New("ops", fastmcp.WithExtension(x))

	got := dial(t, s).call("events/poll", map[string]any{"name": "deploy", "cursor": "c0", "maxEvents": 2}).result

	// The events past the maximum are dropped, and the gap is reported.
	if len(as[[]any](t, got["events"])) != 2 || got["truncated"] != true || got["cursor"] != "c3" {
		t.Fatalf("poll = %v, want 2 events and a gap", got)
	}
}

// firstMessage returns the first SSE data line of resp, or its whole
// body when it is plain JSON.
func firstMessage(t *testing.T, resp *http.Response) string {
	t.Helper()
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
			return data
		}
		if strings.HasPrefix(lines.Text(), "{") {
			return lines.Text()
		}
	}
	t.Fatalf("no message: %v", lines.Err())
	return ""
}

// outcome names what a stream's first message says: "active" for an open
// stream, "-32025" for a refusal past a limit, or else the message.
func outcome(msg string) string {
	switch {
	case strings.Contains(msg, "notifications/events/active"):
		return "active"
	case strings.Contains(msg, "-32025"):
		return "-32025"
	}
	return msg
}

func TestStreamsPastTheLimitsAreRefused(t *testing.T) {
	t.Parallel()
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"alice": {ClientID: "app", Subject: "alice"}, "bob": {ClientID: "app", Subject: "bob"}}}
	cases := map[string]struct {
		limit  events.Option
		tokens []string
		want   []string
	}{
		"per caller": {events.WithStreamLimits(1, 0), []string{"alice", "alice", "bob"}, []string{"active", "-32025", "active"}},
		"in total":   {events.WithStreamLimits(0, 2), []string{"alice", "bob", "bob"}, []string{"active", "active", "-32025"}},
		"no limits":  {events.WithStreamLimits(-1, 0), []string{"alice", "alice", "alice"}, []string{"active", "active", "active"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := events.New(c.limit)
			events.Define[deployed](x, "deploy")
			s := fastmcp.New("ops", fastmcp.WithExtension(x), fastmcp.WithAuth(verifier))
			web := httptest.NewServer(s.Handler())
			t.Cleanup(web.Close)

			var got []string
			for _, token := range c.tokens {
				resp := postEvents(t, web.URL, "events/stream", `"name":"deploy"`, http.Header{"Mcp-Name": {"deploy"}, "Authorization": {"Bearer " + token}})
				t.Cleanup(func() { _ = resp.Body.Close() })
				got = append(got, outcome(firstMessage(t, resp)))
			}

			if !slices.Equal(got, c.want) {
				t.Fatalf("streams got %v, want %v", got, c.want)
			}
		})
	}
}

func TestAStreamOfAnAnonymousCallerCountsOnlyTowardTheTotal(t *testing.T) {
	t.Parallel()
	s, _ := deployServer(events.WithStreamLimits(1, 0))
	first, second := dial(t, s), dial(t, s)

	first.send("events/stream", map[string]any{"name": "deploy"})
	second.send("events/stream", map[string]any{"name": "deploy"})

	// Each frame fails the test unless the stream is open.
	first.frame("active")
	second.frame("active")
}
