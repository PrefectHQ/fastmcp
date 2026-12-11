package fastmcp_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestSnapshotOutsideARequest(t *testing.T) {
	t.Parallel()

	_, ok := fastmcp.Snapshot(t.Context())

	if ok {
		t.Fatal("got a snapshot")
	}
}

// capturedCall is a tools/call an interceptor kept to run later, as a
// task extension does.
type capturedCall struct {
	next fastmcp.ToolCallHandler
	req  *mcp.CallToolRequest
	snap fastmcp.RequestSnapshot
}

// capturingExtension answers every tools/call with a task result and hands
// the call to the test.
type capturingExtension struct {
	fastmcp.BaseExtension
	calls chan capturedCall
}

func (capturingExtension) Identifier() string { return "com.example/capture" }

func (e capturingExtension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	snap, _ := fastmcp.Snapshot(ctx)
	e.calls <- capturedCall{next: next, req: req, snap: snap}
	return &taskResult{Task: map[string]string{"taskId": "t1"}}, nil
}

// capturedAsk calls the tool ask through a capturing extension and returns
// the call it kept.
func capturedAsk(t *testing.T) capturedCall {
	t.Helper()
	ext := capturingExtension{calls: make(chan capturedCall, 1)}
	s := fastmcp.New("detached", fastmcp.WithExtension(ext))
	fastmcp.AddTool(s, "ask", func(ctx context.Context, _ struct{}) (string, error) {
		fastmcp.Logger(ctx).Info("asking")
		fastmcp.Progress(ctx, 1, 2, "half")
		answer, err := fastmcp.Elicit[struct {
			Name string `json:"name"`
		}](ctx, "q", "Name?")
		if err != nil {
			return "", err
		}
		return answer.Value.Name + " " + fastmcp.Headers(ctx).Get("X-Trace") + " " + fastmcp.RequestID(ctx), nil
	})
	if _, err := connect(t, s).CallTool(t.Context(), &mcp.CallToolParams{Name: "ask"}); err != nil {
		t.Fatal(err)
	}
	return <-ext.calls
}

// sinkRecorder is a RequestSink whose log and progress land in a buffer.
type sinkRecorder struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (r *sinkRecorder) sink() fastmcp.RequestSink {
	return fastmcp.RequestSink{
		Log: slog.NewTextHandler(r, nil),
		Progress: func(_ context.Context, _, _ float64, message string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.out.WriteString(message + "\n")
		},
	}
}

func (r *sinkRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.Write(p)
}

func (r *sinkRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

func TestADetachedToolRunsInLegsFromASnapshot(t *testing.T) {
	t.Parallel()
	call := capturedAsk(t)
	snap := call.snap
	snap.Header = http.Header{"X-Trace": {"trace-1"}, "Authorization": {"Bearer secret"}}
	snap.ClientCapabilities = &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}}
	var rec sinkRecorder
	ctx := fastmcp.Detach(context.WithoutCancel(t.Context()), snap, rec.sink())

	first, err := call.next(ctx, call.req)
	if err != nil {
		t.Fatal(err)
	}
	asked, _ := first.(*mcp.CallToolResult)
	retry := *call.req
	params := *call.req.Params
	params.InputResponses = mcp.InputResponseMap{"q": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}}
	params.RequestState = asked.RequestState
	retry.Params = &params
	second, err := call.next(ctx, &retry)
	if err != nil {
		t.Fatal(err)
	}

	done, _ := second.(*mcp.CallToolResult)
	text, _ := done.Content[0].(*mcp.TextContent)
	if _, ok := asked.InputRequests["q"]; !ok || text.Text != "Ada trace-1 "+snap.ID || snap.ID == "" {
		t.Fatalf("got %+v, then %q", asked, text.Text)
	}
	if got := rec.String(); !strings.Contains(got, "msg=asking") || !strings.Contains(got, "half") {
		t.Fatalf("sink got %q", got)
	}
}

func TestASinksStateTTLSetsHowLongItsRequestStateLasts(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ttl  time.Duration
		want string
	}{
		"the sink's":    {time.Hour, "Ada  "},
		"the server's":  {0, "Invalid or expired requestState"},
		"shorter still": {time.Minute, "Invalid or expired requestState"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call := capturedAsk(t)
			snap := fastmcp.RequestSnapshot{ClientCapabilities: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}}}
			synctest.Test(t, func(t *testing.T) {
				ctx := fastmcp.Detach(context.WithoutCancel(t.Context()), snap, fastmcp.RequestSink{StateTTL: tc.ttl})
				first, err := call.next(ctx, call.req)
				if err != nil {
					t.Fatal(err)
				}
				asked, _ := first.(*mcp.CallToolResult)
				retry := *call.req
				params := *call.req.Params
				params.InputResponses = mcp.InputResponseMap{"q": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}}
				params.RequestState = asked.RequestState
				retry.Params = &params

				// The server's WithStateTTL is 10 minutes.
				time.Sleep(30 * time.Minute)
				second, err := call.next(ctx, &retry)

				got := fmt.Sprint(err)
				if err == nil {
					done, _ := second.(*mcp.CallToolResult)
					text, _ := done.Content[0].(*mcp.TextContent)
					got = text.Text
				}
				if !strings.Contains(got, tc.want) {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			})
		})
	}
}

func TestADetachedToolChecksTheSnapshotsCapabilities(t *testing.T) {
	t.Parallel()
	call := capturedAsk(t)
	ctx := fastmcp.Detach(t.Context(), fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})

	_, err := call.next(ctx, call.req)

	if err == nil || !strings.Contains(err.Error(), "elicitation") {
		t.Fatalf("got %v", err)
	}
}

func TestADetachedContextServesTheContextFunctions(t *testing.T) {
	t.Parallel()
	snap := fastmcp.RequestSnapshot{
		ID:                 "7",
		Header:             http.Header{"X-Trace": {"trace-1"}, "Cookie": {"c=1"}},
		ClientCapabilities: &mcp.ClientCapabilities{Sampling: &mcp.SamplingCapabilities{}}, //nolint:staticcheck // SA1019: any declared capability will do
	}

	ctx := fastmcp.Detach(t.Context(), snap, fastmcp.RequestSink{})
	fastmcp.Logger(ctx).Info("dropped")
	fastmcp.Progress(ctx, 1, 1, "dropped")
	again, ok := fastmcp.Snapshot(ctx)

	got := []string{fastmcp.RequestID(ctx), fastmcp.Headers(ctx).Get("X-Trace"), fastmcp.Headers(ctx).Get("Cookie"), fastmcp.AllHeaders(ctx).Get("Cookie")}
	if strings.Join(got, ",") != "7,trace-1,,c=1" || fastmcp.ClientCapabilities(ctx).Sampling == nil || !ok || !jsonEqual(t, again, snap) { //nolint:staticcheck // SA1019: see above
		t.Fatalf("got %q, snapshot %+v", got, again)
	}
}
