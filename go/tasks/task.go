package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// The states of a task's current leg. A leg is one run of the tool: the
// first runs when the task is created, and each later one when the client
// has answered every input request of the leg before it.
const (
	legRunning   = "running"   // waiting for a slot, or running
	legParked    = "parked"    // ended by asking for input
	legCompleted = "completed" // ended with a result
	legFailed    = "failed"    // ended with a JSON-RPC error
)

// A task is one tool call that runs in the background. Its fields above
// the blank line are JSON values, as a backend shared between processes
// would store them, and the ones below it live only in this process.
// The extension's mu guards every field.
type task struct {
	id, prefix   string
	called       string // the name of the tool the client called
	created      time.Time
	updated      time.Time
	pollInterval time.Duration

	leg          int
	state        string
	message      string          // the last progress message of a running leg
	result       json.RawMessage // a completed task's CallToolResult
	err          *jsonrpc.Error  // a failed task's error
	requestState string          // the parked leg's sealed state

	// requests are the parked leg's outstanding input requests, by the
	// key the client answers under, and toolKeys maps each of those keys
	// to the tool's own key for the request.
	requests map[string]json.RawMessage
	toolKeys map[string]string
	// answers are the parked leg's answers so far, by the tool's key.
	answers   map[string]json.RawMessage
	cancelled bool

	// origin is the tools/call request's context, whose values each leg
	// keeps; next runs the call, req is the call, and snap is the
	// request the legs read in place of it.
	origin context.Context
	next   fastmcp.ToolCallHandler
	req    *mcp.CallToolRequest
	snap   fastmcp.RequestSnapshot
	// cancelLeg cancels the running leg; generation changes whenever the
	// task's expiry is set or cleared, so an old expiry timer that fires
	// late does nothing.
	cancelLeg  context.CancelFunc
	expiry     *time.Timer
	generation int
}

// status returns the task's status as the client sees it.
func (t *task) status() string {
	switch {
	case t.cancelled:
		return statusCancelled
	case t.state == legParked:
		return statusInputRequired
	case t.state == legCompleted:
		return statusCompleted
	case t.state == legFailed:
		return statusFailed
	}
	return statusWorking
}

// ended reports whether the task's status is terminal.
func (t *task) ended() bool {
	s := t.status()
	return s == statusCompleted || s == statusFailed || s == statusCancelled
}

// timestamp formats t as Python's datetime.isoformat does for a UTC time.
func timestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000-07:00")
}

// fields returns the task's fields as the wire carries them.
func (t *task) fields(ttl time.Duration) taskFields {
	f := taskFields{
		TaskID:         t.id,
		Status:         t.status(),
		CreatedAt:      timestamp(t.created),
		LastUpdatedAt:  timestamp(t.updated),
		TTLMs:          ttl.Milliseconds(),
		PollIntervalMs: t.pollInterval.Milliseconds(),
	}
	switch f.Status {
	case statusWorking:
		f.StatusMessage = t.message
	case statusFailed:
		f.StatusMessage = t.err.Message
	}
	return f
}

// view returns the result of tasks/get for the task.
func (t *task) view(ttl time.Duration) *getResult {
	res := &getResult{taskFields: t.fields(ttl), ResultType: "complete"}
	switch res.Status {
	case statusCompleted:
		res.Result = t.result
	case statusFailed:
		res.Error = t.err
	case statusInputRequired:
		res.InputRequests = maps.Clone(t.requests)
	}
	return res
}

// record stores how a leg ended: with input requests, a result, or an
// error.
func (t *task) record(res mcp.Result, err error) {
	if err != nil {
		t.fail(err)
		return
	}
	if call, ok := res.(*mcp.CallToolResult); ok && len(call.InputRequests) > 0 {
		t.park(call)
		return
	}
	raw, marshalErr := json.Marshal(res)
	if marshalErr != nil {
		t.fail(marshalErr)
		return
	}
	t.state, t.result = legCompleted, raw
}

// fail ends the task with err: a JSON-RPC error as it is, so a tool's own
// protocol error reaches the client with its code, and anything else as
// an internal error.
func (t *task) fail(err error) {
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		rpcErr = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: err.Error()}
	}
	t.state, t.err = legFailed, rpcErr
}

// park ends the leg with the input requests of res, each under a new key
// that the client answers, and keeps the state res carries for the next
// leg.
func (t *task) park(res *mcp.CallToolResult) {
	t.requests = map[string]json.RawMessage{}
	t.toolKeys = map[string]string{}
	for toolKey, req := range res.InputRequests {
		// Every InputRequest is one of the SDK's types, which marshal, and
		// the one-entry object Marshal writes decodes.
		raw, _ := json.Marshal(mcp.InputRequestMap{toolKey: req})
		var wire map[string]json.RawMessage
		_ = json.Unmarshal(raw, &wire)
		key := newInputKey(t.id)
		t.requests[key] = wire[toolKey]
		t.toolKeys[key] = toolKey
	}
	t.state, t.requestState, t.answers = legParked, res.RequestState, map[string]json.RawMessage{}
}

// answer records the answers among responses to the parked leg's
// requests, and reports whether any matched and whether every request is
// now answered. An answer is checked by decoding it as the input response
// the request asks for, and one that does not decode is a -32602 error.
func (t *task) answer(responses map[string]json.RawMessage) (matched, complete bool, err error) {
	if t.state != legParked {
		return false, false, nil
	}
	answered := map[string]json.RawMessage{}
	for key, raw := range responses {
		toolKey, ok := t.toolKeys[key]
		if !ok {
			continue
		}
		var decoded mcp.InputResponseMap
		one, _ := json.Marshal(map[string]json.RawMessage{toolKey: raw})
		if err := json.Unmarshal(one, &decoded); err != nil {
			return false, false, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid input response for " + key + ": " + err.Error()}
		}
		answered[key] = raw
	}
	for key, raw := range answered {
		t.answers[t.toolKeys[key]] = raw
		delete(t.requests, key)
		delete(t.toolKeys, key)
	}
	return len(answered) > 0, len(t.requests) == 0, nil
}

// nextCall returns the call for the next leg: the original call with the
// answers and the state the parked leg left.
func (t *task) nextCall() *mcp.CallToolRequest {
	req := *t.req
	params := *t.req.Params
	params.InputResponses, params.RequestState = nil, t.requestState
	if len(t.answers) > 0 {
		raw, _ := json.Marshal(t.answers)
		// answer decoded each of these already.
		_ = json.Unmarshal(raw, &params.InputResponses)
	}
	req.Params = &params
	return &req
}
