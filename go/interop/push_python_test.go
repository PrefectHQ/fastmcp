//go:build interop

//nolint:staticcheck // SA1019: sampling, roots, and logging are deprecated in 2026-07-28 and still supported; see SEP-2577.
package interop_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
)

const pushScript = "testdata/push_python_server.py"

// startPushPython runs the Python server of push_python_server.py with
// args and returns its URL. The server prints the port it listens on as its
// first line, and stops when the test ends.
func startPushPython(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(timeout(t))
	cmd := exec.CommandContext(ctx, "uv", append([]string{"run", "--quiet", "--script", pushScript}, args...)...) //nolint:gosec // G204: the tests pass constant arguments
	cmd.Stderr = t.Output()
	// uv starts Python as a child and passes an interrupt on to it, but a
	// kill reaches only uv and leaves Python holding the output pipes.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	port, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("the server printed no port: %v", err)
	}
	return "http://127.0.0.1:" + strings.TrimSpace(port) + "/mcp"
}

// heard collects what the Python server pushes to the client's handlers.
type heard struct {
	mu       sync.Mutex
	progress []string
	logs     []string
	changed  chan struct{}
}

func (h *heard) onProgress(_ context.Context, progress, total float64, message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, _ := json.Marshal([]any{progress, total, message})
	h.progress = append(h.progress, string(data))
}

func (h *heard) onLog(_ context.Context, msg *mcp.LoggingMessageParams) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, _ := json.Marshal(msg.Data)
	h.logs = append(h.logs, string(msg.Level)+" "+string(data))
}

func (h *heard) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.progress, ",") + " | " + strings.Join(h.logs, ",")
}

// answerForm answers a question with "blue", and a request for a number,
// from the task, with 40.
func answerForm(_ context.Context, message string, _ *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	if message == "Another number?" {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": 40}}, nil
	}
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"value": "blue"}}, nil
}

func connectPush(t *testing.T, h *heard, opts ...client.Option) *client.Client {
	t.Helper()
	c, err := client.Connect(timeout(t), client.HTTP(startPushPython(t)), append(opts,
		client.WithEventsExtension(),
		client.WithProgressHandler(h.onProgress),
		client.WithLogHandler(h.onLog),
		client.WithSamplingHandler(model),
		client.WithElicitationHandler(answerForm),
		client.WithRoots(&mcp.Root{URI: "file:///work", Name: "work"}),
		client.WithToolListChanged(func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case h.changed <- struct{}{}:
			default:
			}
		}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestPythonServerPushesReachTheGoClient(t *testing.T) {
	t.Parallel()
	h := &heard{changed: make(chan struct{}, 1)}
	c := connectPush(t, h)
	ctx := timeout(t)

	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"work", nil, "done"},
		{"sample", map[string]any{"prompt": "hello"}, "echo hello"},
		{"ask", map[string]any{"question": "Colour?"}, "accept: blue"},
		{"roots", nil, "file:///work"},
		{"total", map[string]any{"a": 2}, "42"},
	}
	for _, tc := range cases {
		res, err := c.CallTool(ctx, tc.tool, tc.args)
		got := ""
		if err == nil {
			got = firstText(res)
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.tool, got, err, tc.want)
		}
	}
	if got, want := h.String(), `[1,2,"half"] | info {"extra":null,"msg":"working"}`; got != want {
		t.Errorf("heard %s, want %s", got, want)
	}
}

func TestPythonServerTaskRunsInTheBackground(t *testing.T) {
	t.Parallel()
	c := connectPush(t, &heard{changed: make(chan struct{}, 1)})
	ctx := timeout(t)

	task, err := c.CallToolTask(ctx, "total", map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := task.Wait(ctx, "input_required")
	if err != nil {
		t.Fatal(err)
	}
	res, err := task.Result(ctx)
	if err != nil {
		t.Fatal(err)
	}

	got, _ := json.Marshal(res.StructuredContent)
	if waiting.Status != "input_required" || string(got) != `{"result":41}` {
		t.Fatalf("got %s after %s", got, waiting.Status)
	}
}

func TestPythonServerListChangesReachTheGoClient(t *testing.T) {
	t.Parallel()
	h := &heard{changed: make(chan struct{}, 1)}
	acked := make(chan struct{}, 1)
	c := connectPush(t, h, client.WithExtension(ackWatcher{acked}))
	ctx := timeout(t)
	// The client opens its list-changed stream in the background, and the
	// server notifies only the streams it has acknowledged.
	select {
	case <-acked:
	case <-ctx.Done():
		t.Fatal("the server did not acknowledge the list-changed stream")
	}

	if _, err := c.CallTool(ctx, "grow", nil); err != nil {
		t.Fatal(err)
	}

	select {
	case <-h.changed:
	case <-ctx.Done():
		t.Fatal("no list-changed notification arrived")
	}
}

// ackWatcher is a client extension that reports each subscriptions/listen
// stream the server acknowledges.
type ackWatcher struct{ acked chan struct{} }

func (ackWatcher) Identifier() string { return "interop/ack-watcher" }

func (ackWatcher) Settings() map[string]any { return nil }

func (w ackWatcher) Register(c *mcp.Client) {
	c.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "notifications/subscriptions/acknowledged" {
				select {
				case w.acked <- struct{}{}:
				default:
				}
			}
			return next(ctx, method, req)
		}
	})
}

func TestPythonServerEventsReachTheGoClient(t *testing.T) {
	t.Parallel()
	c := connectPush(t, &heard{changed: make(chan struct{}, 1)})
	ctx := timeout(t)
	sub, err := c.SubscribeEvents(ctx, "tick", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	if _, err := c.CallTool(ctx, "fire", map[string]any{"n": 7}); err != nil {
		t.Fatal(err)
	}

	select {
	case event := <-sub.Events():
		if event.Name != "tick" || string(event.Data) != `{"n":7}` || event.Cursor == "" {
			t.Fatalf("got %+v", event)
		}
	case <-ctx.Done():
		t.Fatalf("no event arrived: %v", sub.Err())
	}
}

func TestPythonServerPushesReachTheGoClientOverStdio(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	c, err := client.Connect(ctx, client.Command("uv", "run", "--quiet", "--script", pushScript, "stdio"),
		client.WithEventsExtension(), client.WithElicitationHandler(answerForm))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	sub, err := c.SubscribeEvents(ctx, "tick", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	total, err := c.CallTool(ctx, "total", map[string]any{"a": 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "fire", map[string]any{"n": 8}); err != nil {
		t.Fatal(err)
	}

	select {
	case event := <-sub.Events():
		if got := firstText(total) + " " + string(event.Data); got != `43 {"n":8}` {
			t.Fatalf("got %s", got)
		}
	case <-ctx.Done():
		t.Fatalf("no event arrived: %v", sub.Err())
	}
}

// nextEvent returns the next event of sub, or fails the test when none
// arrives before ctx ends.
func nextEvent(ctx context.Context, t *testing.T, sub *client.EventSubscription) *client.Event {
	t.Helper()
	select {
	case event := <-sub.Events():
		return event
	case <-ctx.Done():
		t.Fatalf("no event arrived: %v", sub.Err())
		return nil
	}
}

func TestPythonServerChecksTheGoClientsEventHeaders(t *testing.T) {
	t.Parallel()
	c := connectPush(t, &heard{changed: make(chan struct{}, 1)})
	ctx := timeout(t)
	sub, err := c.SubscribeEvents(ctx, "commit", map[string]any{"repo": "fastmcp-go"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	for _, repo := range []string{"fastmcp", "fastmcp-go"} {
		if _, err := c.CallTool(ctx, "commit", map[string]any{"repo": repo, "n": 1}); err != nil {
			t.Fatal(err)
		}
	}

	if event := nextEvent(ctx, t, sub); string(event.Data) != `{"repo":"fastmcp-go","n":1}` {
		t.Fatalf("got %s", event.Data)
	}
}

func TestPythonServerWithoutPushIsPolled(t *testing.T) {
	t.Parallel()
	ctx := timeout(t)
	c, err := client.Connect(ctx, client.HTTP(startPushPython(t, "poll")), client.WithEventsExtension())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	sub, err := c.SubscribeEvents(ctx, "commit", map[string]any{"repo": "fastmcp-go"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	for n := range 2 {
		if _, err := c.CallTool(ctx, "commit", map[string]any{"repo": "fastmcp-go", "n": n}); err != nil {
			t.Fatal(err)
		}
	}

	got := string(nextEvent(ctx, t, sub).Data) + " " + string(nextEvent(ctx, t, sub).Data)
	if got != `{"repo":"fastmcp-go","n":0} {"repo":"fastmcp-go","n":1}` {
		t.Fatalf("got %s", got)
	}
}
