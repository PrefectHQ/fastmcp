package client

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tasksExtensionID is the identifier of the tasks extension, under which a
// server runs a tool call as a background task.
const tasksExtensionID = "io.modelcontextprotocol/tasks"

// ErrNotATask is wrapped by the error [Client.CallToolTask] returns when
// the server ran the call at once instead of as a task.
var ErrNotATask = errors.New("the server did not run the call as a task")

// ErrRawUnsupported is wrapped by the error a method returns when it needs
// to read the server's messages below go-sdk, which the client can do only
// over the transports of [HTTP], [Command], a server's InMemory, and
// go-sdk's stdio, pipe, Streamable HTTP, and in-memory transports.
var ErrRawUnsupported = errors.New("the client cannot read raw messages over this transport")

// A TaskStatus is the state of a background task: "working",
// "input_required", "completed", "failed", or "cancelled". A task that is
// completed, failed, or cancelled has ended and does not change again.
type TaskStatus string

// ended reports whether a task in status s has ended.
func (s TaskStatus) ended() bool {
	return s == "completed" || s == "failed" || s == "cancelled"
}

// A Task is the state of a background task, as the server reports it in
// the result of tools/call and of tasks/get.
type Task struct {
	// ID is the server's identifier for the task.
	ID string `json:"taskId"`
	// Status is the task's state.
	Status TaskStatus `json:"status"`
	// CreatedAt and LastUpdatedAt are ISO 8601 times.
	CreatedAt     string `json:"createdAt"`
	LastUpdatedAt string `json:"lastUpdatedAt"`
	// TTLMs is how long, in milliseconds, the server keeps the task after
	// it ends, or nil when the server does not say.
	TTLMs *int64 `json:"ttlMs,omitempty"`
	// StatusMessage describes the status, or is "".
	StatusMessage string `json:"statusMessage,omitempty"`
	// PollIntervalMs is how often, in milliseconds, the server asks to be
	// polled, or nil when it does not say.
	PollIntervalMs *int64 `json:"pollIntervalMs,omitempty"`
	// Result is the call's result, set when the task completed.
	Result *mcp.CallToolResult `json:"result,omitempty"`
	// Error is why the task failed, when the server says.
	Error *jsonrpc.Error `json:"error,omitempty"`
	// InputRequests are the requests the task waits on when its status is
	// input_required, by the key the answer goes back under.
	InputRequests map[string]json.RawMessage `json:"inputRequests,omitempty"`
}

// taskResult is a result that holds a task: tools/call's, with resultType
// "task", and tasks/get's.
type taskResult struct {
	mcp.ResultBase
	Task
	ResultType string `json:"resultType"`
}

// taskParams are the params of tasks/get and tasks/cancel.
type taskParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

// updateTaskParams are the params of tasks/update.
type updateTaskParams struct {
	mcp.ParamsBase
	TaskID         string         `json:"taskId"`
	InputResponses map[string]any `json:"inputResponses"`
}

// emptyResult is the result of tasks/update and tasks/cancel.
type emptyResult struct{ mcp.ResultBase }

// addTaskMethods registers the tasks extension's requests with the SDK.
func addTaskMethods(sdk *mcp.Client) {
	// The names are not standard methods, which is all that can fail.
	_ = mcp.AddSendingCustomMethod[*taskParams, *taskResult](sdk, "tasks/get")
	_ = mcp.AddSendingCustomMethod[*updateTaskParams, *emptyResult](sdk, "tasks/update")
	_ = mcp.AddSendingCustomMethod[*taskParams, *emptyResult](sdk, "tasks/cancel")
}

// taskCall returns ctx with a rawCall that sends Mcp-Name: id over HTTP,
// as the tasks extension asks of requests that name a task.
func taskCall(ctx context.Context, id string) context.Context {
	return withRawCall(ctx, &rawCall{header: http.Header{"Mcp-Name": {id}}})
}

// The poll interval starts at minPollInterval and doubles up to the
// server's pollIntervalMs, or to maxPollInterval when the server gives
// none, so a quick task ends soon after it is done and a long one is
// polled at the server's pace.
const (
	minPollInterval = 20 * time.Millisecond
	maxPollInterval = 500 * time.Millisecond
)

// nextPoll returns how long to wait before the next poll, and the backoff
// for the poll after it.
func nextPoll(task *Task, backoff time.Duration) (wait, next time.Duration) {
	ceiling := maxPollInterval
	if task.PollIntervalMs != nil && *task.PollIntervalMs > 0 {
		ceiling = max(time.Duration(*task.PollIntervalMs)*time.Millisecond, minPollInterval)
	}
	return min(backoff, ceiling), min(2*backoff, ceiling)
}

// A ToolTask is a tool call that the server runs as a background task, as
// Python FastMCP's ToolTask is. [Client.CallToolTask] returns one.
type ToolTask struct {
	c    *Client
	tool string
	task Task
}

// ID returns the server's identifier for the task.
func (t *ToolTask) ID() string { return t.task.ID }

// Status asks the server for the task's state with tasks/get.
func (t *ToolTask) Status(ctx context.Context) (*Task, error) { return t.c.getTask(ctx, t.task.ID) }

// waitLimit is how long [ToolTask.Wait] waits, as Python FastMCP's
// ToolTask.wait does by default.
var waitLimit = 300 * time.Second

// Wait polls the task until its status is status, or until it has ended.
// Pass "" to wait only for the end. It does not answer the task's input
// requests, so Wait(ctx, "input_required") returns a task whose
// InputRequests the caller can answer; a task that ends first is returned
// as it ended, so check its Status. Wait gives up after 300 seconds, as
// Python FastMCP's ToolTask.wait does by default, with an error that
// wraps [ErrTimeout]; ctx can end it sooner.
func (t *ToolTask) Wait(ctx context.Context, status TaskStatus) (*Task, error) {
	limit := waitLimit
	ctx, unbind := t.c.bind(ctx)
	defer unbind()
	ctx, cancel := context.WithTimeoutCause(ctx, limit, ErrTimeout)
	defer cancel()
	task, err := t.wait(ctx, status)
	if err != nil && closedBy(ctx) {
		return nil, fmt.Errorf("client: task %s: %w", t.task.ID, errClosed)
	}
	if err != nil && errors.Is(context.Cause(ctx), ErrTimeout) {
		target := cmp.Or(string(status), "an end")
		return nil, fmt.Errorf("client: task %s did not reach %s within %v: %w", t.task.ID, target, limit, ErrTimeout)
	}
	return task, err
}

func (t *ToolTask) wait(ctx context.Context, status TaskStatus) (*Task, error) {
	backoff := minPollInterval
	for {
		task, err := t.Status(ctx)
		if err != nil {
			return nil, err
		}
		if task.Status == status || task.Status.ended() {
			return task, nil
		}
		var wait time.Duration
		wait, backoff = nextPoll(task, backoff)
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// Result polls the task until it ends, answering its input requests with
// the [WithElicitationHandler] handler, and returns the call's result. A task
// that failed or was cancelled returns a [*ToolCallError], as does a
// result with isError set.
func (t *ToolTask) Result(ctx context.Context) (*mcp.CallToolResult, error) {
	res, err := t.c.finishTask(ctx, t.task.ID)
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, &ToolCallError{Tool: t.tool, Message: errorMessage(t.tool, res), Result: res}
	}
	return res, nil
}

// Cancel asks the server to cancel the task with tasks/cancel. The task
// may still end in another state.
func (t *ToolTask) Cancel(ctx context.Context) error {
	params := &taskParams{TaskID: t.task.ID}
	_, err := mcp.CallCustomMethod[*taskParams, *emptyResult](taskCall(ctx, t.task.ID), t.c.session, "tasks/cancel", params)
	return err
}

// CallToolTask calls the named tool with args, like [Client.CallTool], and
// returns as soon as the server has started it as a background task, as
// Python FastMCP's call_tool_task does. The server decides which calls
// run as tasks; a call it runs at once returns an error that wraps
// [ErrNotATask]. It needs a transport that the client can read raw
// messages from, and returns an error that wraps [ErrRawUnsupported] over
// any other.
func (c *Client) CallToolTask(ctx context.Context, name string, args any) (*ToolTask, error) {
	if !c.tapped {
		return nil, fmt.Errorf("client: CallToolTask: %w", ErrRawUnsupported)
	}
	call := &rawCall{}
	if _, err := c.session.CallTool(withRawCall(ctx, call), &mcp.CallToolParams{Name: name, Arguments: args}); err != nil {
		return nil, err
	}
	task, ok := asTask(call.lastResult())
	if !ok {
		return nil, fmt.Errorf("client: tool %q: %w", name, ErrNotATask)
	}
	return &ToolTask{c: c, tool: name, task: *task}, nil
}

// asTask returns the task in a tools/call result, and whether there is
// one.
func asTask(raw json.RawMessage) (*Task, bool) {
	var res taskResult
	if json.Unmarshal(raw, &res) != nil || res.ResultType != "task" {
		return nil, false
	}
	return &res.Task, true
}

// getTask sends tasks/get, and refuses a result about another task.
func (c *Client) getTask(ctx context.Context, id string) (*Task, error) {
	res, err := mcp.CallCustomMethod[*taskParams, *taskResult](taskCall(ctx, id), c.session, "tasks/get", &taskParams{TaskID: id})
	if err != nil {
		return nil, err
	}
	if res.ID != "" && res.ID != id {
		return nil, fmt.Errorf("client: tasks/get for task %s returned task %s", id, res.ID)
	}
	res.ID = id
	return &res.Task, nil
}

// finishTaskWithin is finishTask bounded by the [WithTimeout] limit, if
// any, which bounds the whole task from its first poll, its input
// requests included, as Python FastMCP's timeout bounds a call that runs
// as a task.
func (c *Client) finishTaskWithin(ctx context.Context, id string) (*mcp.CallToolResult, error) {
	if c.timeout <= 0 {
		return c.finishTask(ctx, id)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, c.timeout, ErrTimeout)
	defer cancel()
	res, err := c.finishTask(ctx, id)
	if err != nil && errors.Is(context.Cause(ctx), ErrTimeout) {
		return nil, fmt.Errorf("client: task %s did not finish within %v: %w", id, c.timeout, ErrTimeout)
	}
	return res, err
}

// finishTask polls the task with id until it ends, answering its input
// requests, and returns its result: the call's, or for a task that failed
// or was cancelled, a result with isError set that says so, as the result
// of a tool that failed would. [Client.Close] ends it.
func (c *Client) finishTask(ctx context.Context, id string) (*mcp.CallToolResult, error) {
	ctx, unbind := c.bind(ctx)
	defer unbind()
	res, err := c.pollTask(ctx, id)
	if err != nil && closedBy(ctx) {
		return nil, fmt.Errorf("client: task %s: %w", id, errClosed)
	}
	return res, err
}

func (c *Client) pollTask(ctx context.Context, id string) (*mcp.CallToolResult, error) {
	backoff := minPollInterval
	for {
		task, err := c.getTask(ctx, id)
		if err != nil {
			return nil, err
		}
		switch task.Status {
		case "completed":
			if task.Result == nil {
				return &mcp.CallToolResult{}, nil
			}
			return task.Result, nil
		case "failed", "cancelled":
			return failedTask(task), nil
		case "input_required":
			if err := c.answerTask(ctx, id, task); err != nil {
				return nil, err
			}
			backoff = minPollInterval
			continue
		}
		var wait time.Duration
		wait, backoff = nextPoll(task, backoff)
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// failedTask returns the error result for a task that failed or was
// cancelled, with the best message the server gave.
func failedTask(task *Task) *mcp.CallToolResult {
	message := fmt.Sprintf("task %s was cancelled", task.ID)
	if task.Status == "failed" {
		switch {
		case task.Error != nil && task.Error.Message != "":
			message = task.Error.Message
		case task.StatusMessage != "":
			message = task.StatusMessage
		default:
			message = fmt.Sprintf("task %s failed", task.ID)
		}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: message}}, IsError: true}
}

// answerTask answers each input request of a task that waits on input with
// the elicitation handler, and sends the answers with tasks/update. Only
// elicitation can be answered, as in Python FastMCP: the tasks extension
// carries no sampling or roots requests.
func (c *Client) answerTask(ctx context.Context, id string, task *Task) error {
	if c.elicit == nil {
		return fmt.Errorf("client: task %s asks for input, and the client has no elicitation handler", task.ID)
	}
	answers := make(map[string]any, len(task.InputRequests))
	for key, raw := range task.InputRequests {
		var req struct {
			Method string            `json:"method"`
			Params *mcp.ElicitParams `json:"params"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.Method != "elicitation/create" || req.Params == nil {
			return fmt.Errorf("client: task %s asks for input with %q, which the client cannot answer; only elicitation/create is supported", task.ID, req.Method)
		}
		answer, err := c.elicitWithin(ctx, req.Params)
		if err != nil {
			return fmt.Errorf("client: answering task %s: %w", task.ID, err)
		}
		answers[key] = answer
	}
	params := &updateTaskParams{TaskID: id, InputResponses: answers}
	_, err := mcp.CallCustomMethod[*updateTaskParams, *emptyResult](taskCall(ctx, id), c.session, "tasks/update", params)
	return err
}

// elicitWithin runs the elicitation handler, and returns ctx's error when
// ctx ends first, without waiting for a handler that ignores ctx, as
// Python FastMCP bounds a task's input requests by the call's timeout.
func (c *Client) elicitWithin(ctx context.Context, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	type answer struct {
		res *mcp.ElicitResult
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		res, err := c.elicit(ctx, &mcp.ElicitRequest{Session: c.session, Params: params})
		answered <- answer{res, err}
	}()
	select {
	case a := <-answered:
		return a.res, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// sleep waits for d, or returns ctx's error when ctx ends first.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
