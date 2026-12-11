package client_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// wireTask is a task as the tasks extension writes it.
type wireTask struct {
	mcp.ResultBase
	TaskID         string              `json:"taskId"`
	Status         string              `json:"status"`
	CreatedAt      string              `json:"createdAt"`
	LastUpdatedAt  string              `json:"lastUpdatedAt"`
	PollIntervalMs int                 `json:"pollIntervalMs,omitempty"`
	StatusMessage  string              `json:"statusMessage,omitempty"`
	Result         *mcp.CallToolResult `json:"result,omitempty"`
	Error          *jsonrpc.Error      `json:"error,omitempty"`
	InputRequests  map[string]any      `json:"inputRequests,omitempty"`
	ResultType     string              `json:"resultType"`
}

type taskIDParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

type taskUpdateParams struct {
	mcp.ParamsBase
	TaskID         string                    `json:"taskId"`
	InputResponses map[string]map[string]any `json:"inputResponses"`
}

type emptyResult struct{ mcp.ResultBase }

// taskRunner is a tasks extension that runs the calls of some tools as
// tasks, whose states follow a script by tool name:
//
//	greet     working, then input_required for a name, then completed
//	          with "hello <name>"
//	fail      failed, with the error "the build broke"
//	stalled   failed, with the status message "stalled"
//	vanish    failed, with no message
//	empty     completed, with no result
//	lost      a task that tasks/get does not know
//	sample    input_required for a sampling request
//	forever   working until tasks/cancel, then cancelled
//	sluggish  working, polled at most every 100s
//	imposter  reported by tasks/get as another task, waiting on input
//	hanging   no answer to tasks/get until the request or the test ends;
//	          hung, when set, receives a value as each one starts
//
// Over HTTP each tasks/* request must carry Mcp-Name: <taskId>.
type taskRunner struct {
	fastmcp.BaseExtension

	mu    sync.Mutex
	tasks map[string]*scriptedTask
	hung  chan<- struct{}
	// testDone ends a hanging tasks/get whose request does not end, as
	// one over stdio does not when the client goes away mid-request.
	testDone <-chan struct{}
}

type scriptedTask struct {
	tool      string
	polls     int
	name      string
	cancelled bool
}

func newTaskRunner() *taskRunner { return &taskRunner{tasks: map[string]*scriptedTask{}} }

func (r *taskRunner) Identifier() string { return "io.modelcontextprotocol/tasks" }

func (r *taskRunner) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	if !fastmcp.ClientSupportsExtension(ctx, "io.modelcontextprotocol/tasks") || req.Params.Name == "now" {
		return next(ctx, req)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id := fmt.Sprintf("task-%d", len(r.tasks)+1)
	if req.Params.Name != "lost" {
		r.tasks[id] = &scriptedTask{tool: req.Params.Name}
	}
	return &wireTask{TaskID: id, Status: "working", CreatedAt: "2026-12-10T00:00:00Z", LastUpdatedAt: "2026-12-10T00:00:00Z", PollIntervalMs: 1, ResultType: "task"}, nil
}

func (r *taskRunner) Methods() []fastmcp.Method {
	return []fastmcp.Method{
		fastmcp.CustomMethod("tasks/get", r.getOrHang),
		fastmcp.CustomMethod("tasks/update", r.update),
		fastmcp.CustomMethod("tasks/cancel", r.cancel),
	}
}

// lookup returns the task with id, checking the Mcp-Name header over HTTP.
func (r *taskRunner) lookup(ctx context.Context, id string) (*scriptedTask, error) {
	if fastmcp.Transport(ctx) == "streamable-http" && fastmcp.Headers(ctx).Get("Mcp-Name") != id {
		return nil, &jsonrpc.Error{Code: -32020, Message: "Mcp-Name does not name the task"}
	}
	task, ok := r.tasks[id]
	if !ok {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "no task " + id}
	}
	return task, nil
}

// getOrHang serves tasks/get, except for the task of the tool "hanging",
// which it answers only with the request's error once the request ends.
func (r *taskRunner) getOrHang(ctx context.Context, p *taskIDParams) (*wireTask, error) {
	r.mu.Lock()
	task := r.tasks[p.TaskID]
	r.mu.Unlock()
	if task == nil || task.tool != "hanging" {
		return r.get(ctx, p)
	}
	if r.hung != nil {
		r.hung <- struct{}{}
	}
	select {
	case <-ctx.Done():
	case <-r.testDone:
	}
	return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the poll was abandoned"}
}

func (r *taskRunner) get(ctx context.Context, p *taskIDParams) (*wireTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	task, err := r.lookup(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	task.polls++
	res := &wireTask{TaskID: p.TaskID, Status: "working", CreatedAt: "2026-12-10T00:00:00Z", LastUpdatedAt: "2026-12-10T00:00:01Z", PollIntervalMs: 1, ResultType: "complete"}
	switch {
	case task.cancelled:
		res.Status = "cancelled"
	case task.tool == "greet" && task.name != "":
		res.Status = "completed"
		res.Result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello " + task.name}}}
	case task.tool == "greet" && task.polls > 1:
		res.Status = "input_required"
		res.InputRequests = map[string]any{"name": map[string]any{
			"method": "elicitation/create",
			"params": map[string]any{"message": "Name?", "requestedSchema": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}},
		}}
	case task.tool == "fail":
		res.Status = "failed"
		res.Error = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the build broke"}
	case task.tool == "vanish":
		res.Status = "failed"
	case task.tool == "stalled":
		res.Status = "failed"
		res.StatusMessage = "stalled"
	case task.tool == "empty":
		res.Status = "completed"
	case task.tool == "sluggish":
		res.PollIntervalMs = 100_000
	case task.tool == "imposter":
		res.TaskID = "task-other"
		res.Status = "input_required"
		res.InputRequests = map[string]any{"name": map[string]any{"method": "elicitation/create", "params": map[string]any{"message": "Name?", "requestedSchema": map[string]any{"type": "object"}}}}
	case task.tool == "sample":
		res.Status = "input_required"
		res.InputRequests = map[string]any{"text": map[string]any{"method": "sampling/createMessage", "params": map[string]any{"messages": []any{}, "maxTokens": 1}}}
	}
	return res, nil
}

func (r *taskRunner) update(ctx context.Context, p *taskUpdateParams) (*emptyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	task, err := r.lookup(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	answer := p.InputResponses["name"]
	content, _ := answer["content"].(map[string]any)
	task.name, _ = content["name"].(string)
	return &emptyResult{}, nil
}

func (r *taskRunner) cancel(ctx context.Context, p *taskIDParams) (*emptyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	task, err := r.lookup(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	task.cancelled = true
	return &emptyResult{}, nil
}

// taskServer serves the tools the taskRunner runs as tasks, and "now",
// which it runs at once.
func taskServer(t *testing.T) *fastmcp.Server {
	t.Helper()
	s := started(t, fastmcp.WithExtension(newTaskRunner()))
	for _, name := range []string{"greet", "fail", "stalled", "vanish", "empty", "lost", "sample", "forever", "sluggish", "imposter", "now"} {
		addTool(s, name, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran " + name}}}, nil
		})
	}
	return s
}

// started returns a server with opts that has started, and shuts it down
// when the test ends.
func started(t *testing.T, opts ...fastmcp.ServerOption) *fastmcp.Server {
	t.Helper()
	s := fastmcp.New("started", append(opts, fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))))...)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.WithoutCancel(t.Context())) })
	return s
}

// answerName answers an elicitation with the name "Ada".
func answerName(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}, nil
}

func TestCallToolFollowsATaskToItsResult(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, taskServer(t), client.WithElicitationHandler(answerName))

			got, err := client.CallToolAs[string](t.Context(), c, "greet", nil)

			if err != nil || got != "hello Ada" {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestCallToolReportsATaskThatDidNotComplete(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tool, want string
	}{
		{"fail", "the build broke"},
		{"stalled", "stalled"},
		{"vanish", "task task-1 failed"},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			c := connect(t, taskServer(t))

			_, err := c.CallTool(t.Context(), tc.tool, nil)

			var toolErr *client.ToolCallError
			if !errors.As(err, &toolErr) || toolErr.Message != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCallToolFailsOnInputATaskCannotGet(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tool string
		opts []client.Option
		want string
	}{
		{"no handler", "greet", nil, "no elicitation handler"},
		{"sampling", "sample", []client.Option{client.WithElicitationHandler(answerName)}, `"sampling/createMessage"`},
		{"handler error", "greet", []client.Option{client.WithElicitationHandler(refuse)}, "no thanks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := connect(t, taskServer(t), tc.opts...)

			_, err := c.CallTool(t.Context(), tc.tool, nil)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func refuse(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return nil, errors.New("no thanks")
}

func TestCallToolTaskReturnsOnceTheTaskStarts(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, taskServer(t), client.WithElicitationHandler(answerName))
			ctx := t.Context()

			task, err := c.CallToolTask(ctx, "greet", nil)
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

			got := strings.Join([]string{task.ID(), string(waiting.Status), textOf(res.Content[0])}, " ")
			if got != "task-1 input_required hello Ada" {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestToolTaskCancelEndsTheTask(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t))
	ctx := t.Context()
	task, err := c.CallToolTask(ctx, "forever", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := task.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	ended, waitErr := task.Wait(ctx, "")
	_, resultErr := task.Result(ctx)

	if waitErr != nil || ended.Status != "cancelled" || resultErr == nil || resultErr.Error() != "task task-1 was cancelled" {
		t.Fatalf("got %v, %v, %v", ended, waitErr, resultErr)
	}
}

func TestCallToolTaskFailsForACallThatRanAtOnce(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t))

	_, err := c.CallToolTask(t.Context(), "now", nil)

	if !errors.Is(err, client.ErrNotATask) {
		t.Fatalf("got %v", err)
	}
}

func TestCallToolReturnsAnEmptyResultForATaskThatCompletedWithoutOne(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t))

	res, err := c.CallTool(t.Context(), "empty", nil)

	if err != nil || len(res.Content) != 0 {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestATaskTheServerLostFailsEveryWayItIsFollowed(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t))
	ctx := t.Context()
	task, err := c.CallToolTask(ctx, "lost", nil)
	if err != nil {
		t.Fatal(err)
	}

	_, waitErr := task.Wait(ctx, "")
	_, resultErr := task.Result(ctx)
	_, callErr := c.CallTool(ctx, "lost", nil)

	for _, err := range []error{waitErr, resultErr, callErr} {
		if err == nil || !strings.Contains(err.Error(), "no task") {
			t.Fatalf("got %v, %v, %v", waitErr, resultErr, callErr)
		}
	}
}

func TestCallToolTaskFailsOnAClosedClient(t *testing.T) {
	t.Parallel()

	_, err := closedClient(t).CallToolTask(t.Context(), "greet", nil)

	if err == nil {
		t.Fatal("called a tool on a closed client")
	}
}

func TestFollowingATaskStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, taskServer(t))
		task, err := c.CallToolTask(t.Context(), "forever", nil)
		if err != nil {
			t.Fatal(err)
		}
		// The client polls every 20ms here, and each deadline falls
		// between two polls.
		waitCtx, cancelWait := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancelWait()
		_, waitErr := task.Wait(waitCtx, "completed")
		callCtx, cancelCall := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancelCall()
		_, callErr := c.CallTool(callCtx, "forever", nil)

		if !errors.Is(waitErr, context.DeadlineExceeded) || !errors.Is(callErr, context.DeadlineExceeded) {
			t.Fatalf("got %v, %v", waitErr, callErr)
		}
	})
}

func TestTasksWorkOverGoSDKsOwnHTTPTransport(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(taskServer(t).Handler())
	t.Cleanup(ts.Close)
	c, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: ts.URL, HTTPClient: ts.Client()},
		client.WithElicitationHandler(answerName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	got, err := client.CallToolAs[string](t.Context(), c, "greet", nil)

	if err != nil || got != "hello Ada" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCallToolRefusesATaskReportedUnderAnotherID(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t), client.WithElicitationHandler(answerName))

	_, err := c.CallTool(t.Context(), "imposter", nil)

	if err == nil || !strings.Contains(err.Error(), "for task task-1 returned task task-other") {
		t.Fatalf("got %v", err)
	}
}

func TestWaitReturnsATaskThatEndedBeforeTheStatus(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t))
	task, err := c.CallToolTask(t.Context(), "empty", nil)
	if err != nil {
		t.Fatal(err)
	}

	got, err := task.Wait(t.Context(), "input_required")

	if err != nil || got.Status != "completed" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestWaitGivesUpAfterPythonsDefault(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, taskServer(t))
		task, err := c.CallToolTask(t.Context(), "sluggish", nil)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()

		_, err = task.Wait(t.Context(), "")

		if !errors.Is(err, client.ErrTimeout) || time.Since(start) != 300*time.Second {
			t.Fatalf("got %v after %v", err, time.Since(start))
		}
	})
}

// stuck answers each question after a minute, whatever its context says.
func stuck(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	time.Sleep(time.Minute)
	return &mcp.ElicitResult{Action: "cancel"}, nil
}

func TestWithTimeoutBoundsACallThatRunsAsATask(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, tool string
	}{
		{"polling", "forever"},
		{"answering input", "greet"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := connect(t, taskServer(t), client.WithTimeout(time.Second), client.WithElicitationHandler(stuck))
				start := time.Now()

				_, err := c.CallTool(t.Context(), tc.tool, nil)

				if !errors.Is(err, client.ErrTimeout) || time.Since(start) != time.Second {
					t.Fatalf("got %v after %v", err, time.Since(start))
				}
				// The bubble must outlive the handler the call left behind.
				time.Sleep(time.Minute)
			})
		})
	}
}

func TestWithTimeoutLetsATaskThatFinishesInTimeReturn(t *testing.T) {
	t.Parallel()
	c := connect(t, taskServer(t), client.WithTimeout(time.Minute), client.WithElicitationHandler(answerName))

	res, err := c.CallTool(t.Context(), "greet", nil)

	if err != nil || textOf(res.Content[0]) != "hello Ada" {
		t.Fatalf("got %v, %v", res, err)
	}
}
