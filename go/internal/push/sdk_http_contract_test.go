package push_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// The tests in this file pin the go-sdk behavior that HTTP push relies on.
// When one fails after a go-sdk upgrade, read the package comment before
// changing the test: the push mechanism may need to change with it.

// serveSDK serves one POST of a test/push call with pushes to s, with no
// keep-alive, writing the response to w, and returns once the response is
// complete.
func serveSDK(s *mcp.Server, w http.ResponseWriter, pushes int) {
	sdkHTTP(s, -1).ServeHTTP(w, postCall(context.Background(), pushes))
}

// events returns the data of each event in w's body, in order, failing
// the test when the body is not an SSE stream.
func events(t *testing.T, w *basicWriter) []string {
	t.Helper()
	blocks, err := parseSSE(w.body())
	if err != nil {
		t.Fatalf("body %q: %v", w.body(), err)
	}
	var out []string
	for _, b := range blocks {
		if b.comment == "" {
			out = append(out, b.data)
		}
	}
	return out
}

// Pushes are whole events between the SDK's writes only because the SDK
// writes each event, and each keep-alive comment, in one Write.
func TestSDKWritesEachSSEEventAndCommentInOneWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newFlushingWriter()
		s := newSDKServer(t, func(ctx context.Context, ss *mcp.ServerSession, p *pushParams) (*pushResult, error) {
			_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: "t", Progress: 1})
			// Fake time passes only while every goroutine waits, so
			// sleeping past the interval is when the keep-alive writes.
			time.Sleep(3 * time.Second)
			return pushN(ctx, ss, p)
		})

		// The keep-alive goroutine ends with the request's context, and a
		// bubble may not end while it runs.
		ctx, cancel := context.WithCancel(context.Background())
		sdkHTTP(s, time.Second).ServeHTTP(w.basicWriter, postCall(ctx, 1))
		cancel()

		shapes := map[string]int{}
		for _, write := range w.writeList() {
			shapes[shape(write)]++
		}
		if shapes["comment"] == 0 || shapes["event"] != 3 || len(shapes) != 2 {
			t.Fatalf("write shapes %v in %q", shapes, w.writeList())
		}
	})
}

// shape says what one Write held: "comment" or "event" for one whole SSE
// block of that kind, and "malformed" for anything else.
func shape(write string) string {
	blocks, err := parseSSE(write)
	switch {
	case err != nil || len(blocks) != 1:
		return "malformed"
	case blocks[0].comment != "":
		return "comment"
	}
	return "event"
}

// A push writes no headers, so the SDK must have set them before the
// handler runs, and must answer a call with an event stream.
func TestSDKSetsTheSSEHeadersBeforeTheHandlerRuns(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	serveSDK(newSDKServer(t, pushN), w, 1)

	got := kinds(t, events(t, w))
	if w.statusCode() != http.StatusOK || w.contentType() != "text/event-stream" ||
		!slices.Equal(got, []string{"notifications/test", "response"}) {
		t.Fatalf("status %d, content type %q, messages %v", w.statusCode(), w.contentType(), got)
	}
}

func TestSDKAnswersACallWithAnEventStream(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()

	serveSDK(newSDKServer(t, pushN), w, 0)

	if w.contentType() != "text/event-stream" || !slices.Equal(kinds(t, events(t, w)), []string{"response"}) {
		t.Fatalf("content type %q, body %q", w.contentType(), w.body())
	}
}

// The pusher reaches the handler only because a stateless POST's session,
// and so the handler's context, derives from the request's context.
func TestSDKGivesTheHandlerTheRequestsContext(t *testing.T) {
	t.Parallel()
	var found bool
	s := newSDKServer(t, func(ctx context.Context, _ *mcp.ServerSession, _ *pushParams) (*pushResult, error) {
		_, found = push.From(ctx)
		return &pushResult{}, nil
	})

	serveSDK(s, newBasicWriter(), 0)

	if !found {
		t.Fatal("the handler's context has no pusher")
	}
}

// errorStatuses are the error codes the SDK sends with their own HTTP
// status under 2026-07-28, and that status.
var errorStatuses = map[string]struct {
	code   int64
	status int
}{
	"method not found":             {jsonrpc.CodeMethodNotFound, http.StatusNotFound},
	"invalid params":               {jsonrpc.CodeInvalidParams, http.StatusBadRequest},
	"missing client capabilities":  {mcp.CodeMissingRequiredClientCapabilities, http.StatusBadRequest},
	"unsupported protocol version": {mcp.CodeUnsupportedProtocolVersion, http.StatusBadRequest},
}

// The SDK decides whether it may still send these errors with their own
// status from its own writes alone, so the push writer has to frame them
// after a push. This pins that the SDK still sends them bare.
func TestSDKSendsMappedErrorsBareWhenItHasNotWritten(t *testing.T) {
	t.Parallel()
	for name, tc := range errorStatuses {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newBasicWriter()

			serveSDK(newSDKServer(t, failAfterPushes(tc.code)), w, 0)

			if w.statusCode() != tc.status || w.contentType() != "application/json" {
				t.Fatalf("status %d, content type %q, body %q", w.statusCode(), w.contentType(), w.body())
			}
			if got := kinds(t, []string{w.body()}); got[0] != "error "+strconv.FormatInt(tc.code, 10) {
				t.Fatalf("body %q", w.body())
			}
		})
	}
}

func TestAPushedStreamCarriesMappedErrorsAsEvents(t *testing.T) {
	t.Parallel()
	for name, tc := range errorStatuses {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newBasicWriter()

			serveSDK(newSDKServer(t, failAfterPushes(tc.code)), w, 1)

			got := kinds(t, events(t, w))
			want := []string{"notifications/test", "error " + strconv.FormatInt(tc.code, 10)}
			if w.statusCode() != http.StatusOK || w.contentType() != "text/event-stream" || !slices.Equal(got, want) {
				t.Fatalf("status %d, content type %q, messages %v", w.statusCode(), w.contentType(), got)
			}
		})
	}
}

// The SDK writes the response only after its receiving middleware
// returns, so push.Scope closes the pusher before the response: a
// goroutine that pushes until it is refused never pushes after it.
//
// The goroutine pushes with a context that does not end with the request,
// because go-sdk cancels the request's context once it has written the
// response, and a push that saw that first would be refused with the
// context's error instead of ErrClosed.
func TestSDKWritesTheResponseAfterTheMiddlewareReturns(t *testing.T) {
	t.Parallel()
	w := newBasicWriter()
	refused := make(chan error, 1)
	s := newSDKServer(t, func(ctx context.Context, _ *mcp.ServerSession, _ *pushParams) (*pushResult, error) {
		pusher, _ := push.From(ctx)
		pushCtx := context.WithoutCancel(ctx)
		first := make(chan struct{})
		go func() {
			for i := 0; ; i++ {
				err := pusher.Notify(pushCtx, "notifications/test", map[string]int{"n": i})
				if i == 0 {
					close(first)
				}
				if err != nil {
					refused <- err
					return
				}
			}
		}()
		<-first
		return &pushResult{}, nil
	})

	serveSDK(s, w, 0)

	got := kinds(t, events(t, w))
	if err := <-refused; !errors.Is(err, push.ErrClosed) || got[len(got)-1] != "response" {
		t.Fatalf("refused with %v; messages end %v", err, got[max(0, len(got)-3):])
	}
}

// teeTransport keeps a copy of every response body the client reads.
type teeTransport struct{ copy *lockedBuffer }

func (tt teeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if r.Header.Get("Mcp-Method") == testMethod {
		resp.Body = &tap{Reader: io.TeeReader(resp.Body, tt.copy), Closer: resp.Body}
	}
	return resp, nil
}

// Pushes from many goroutines interleave with the SDK's events and
// keep-alive comments event by event on a real HTTP connection, and a
// go-sdk client skips the notifications it does not know and still gets
// its result.
func TestPushesInterleaveWithTheSDKsEvents(t *testing.T) {
	t.Parallel()
	web := httptest.NewServer(sdkHTTP(newSDKServer(t, pushFromWorkers), time.Millisecond))
	t.Cleanup(web.Close)
	body := &lockedBuffer{}
	c := mcp.NewClient(&mcp.Implementation{Name: "contract", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*pushParams, *pushResult](c, testMethod); err != nil {
		t.Fatal(err)
	}
	transport := &mcp.StreamableClientTransport{Endpoint: web.URL, MaxRetries: -1, HTTPClient: &http.Client{Transport: teeTransport{body}}}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := mcp.CallCustomMethod[*pushParams, *pushResult](t.Context(), cs, testMethod, &pushParams{Pushes: 50})

	if err != nil || res.Pushed != 400 {
		t.Fatalf("result %+v, %v", res, err)
	}
	blocks, err := parseSSE(body.String())
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, b := range blocks {
		if b.comment == "" {
			counts[kinds(t, []string{b.data})[0]]++
		}
	}
	if counts["notifications/test"] != 400 || counts["notifications/progress"] != 100 || counts["response"] != 1 {
		t.Fatalf("messages %v", counts)
	}
}

// go-sdk's stateless handler closes the POST's session before it returns,
// and closing waits for the session's handlers, so ServeHTTP outlasts a
// handler even when the client has gone away. push.Handler refuses pushes
// after ServeHTTP returns either way; this pins that a handler which
// outlives its client can still push until go-sdk gives up the writer.
func TestSDKServeHTTPWaitsForAHandlerThatOutlivesItsClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := newSDKServer(t, func(ctx context.Context, _ *mcp.ServerSession, _ *pushParams) (*pushResult, error) {
			<-ctx.Done()
			<-release
			return &pushResult{}, nil
		})
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan struct{})
		go func() {
			defer close(served)
			sdkHTTP(s, -1).ServeHTTP(newBasicWriter(), postCall(ctx, 0))
		}()

		synctest.Wait()
		cancel()
		synctest.Wait()
		returnedEarly := isClosed(served)
		close(release)
		<-served

		if returnedEarly {
			t.Fatal("ServeHTTP returned while the handler was still running")
		}
	})
}

// isClosed reports whether ch is closed, without waiting.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
