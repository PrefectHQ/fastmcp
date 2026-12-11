package tasks

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ExtensionID is the identifier of the tasks extension (SEP-2663).
const ExtensionID = "io.modelcontextprotocol/tasks"

// The statuses of a task. completed, failed, and cancelled are terminal.
const (
	statusWorking       = "working"
	statusInputRequired = "input_required"
	statusCompleted     = "completed"
	statusFailed        = "failed"
	statusCancelled     = "cancelled"
)

// taskFields are the fields of the extension's Task, which every result
// about a task carries.
type taskFields struct {
	TaskID         string `json:"taskId"`
	Status         string `json:"status"`
	CreatedAt      string `json:"createdAt"`
	LastUpdatedAt  string `json:"lastUpdatedAt"`
	TTLMs          int64  `json:"ttlMs"`
	StatusMessage  string `json:"statusMessage,omitempty"`
	PollIntervalMs int64  `json:"pollIntervalMs"`
}

// createResult is the result of a tools/call that runs as a task. Its
// resultType "task" tells it from a CallToolResult.
type createResult struct {
	mcp.ResultBase
	taskFields
	ResultType string `json:"resultType"`
}

// getResult is the result of tasks/get: the task, with the call's result
// when it completed, its error when it failed, and its input requests
// when it waits on input.
type getResult struct {
	mcp.ResultBase
	taskFields
	ResultType    string                     `json:"resultType"`
	Result        json.RawMessage            `json:"result,omitempty"`
	Error         *jsonrpc.Error             `json:"error,omitempty"`
	InputRequests map[string]json.RawMessage `json:"inputRequests,omitempty"`
}

// ackResult is the result of tasks/update and tasks/cancel.
type ackResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

func ack() *ackResult { return &ackResult{ResultType: "complete"} }

// taskParams are the params of tasks/get and tasks/cancel.
type taskParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

// updateParams are the params of tasks/update.
type updateParams struct {
	mcp.ParamsBase
	TaskID         string                     `json:"taskId"`
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
}

// notFound is the one error for a task that does not exist, has expired,
// or belongs to another caller, so a caller cannot tell another's task
// from none, as in Python FastMCP.
func notFound(id string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("Task %s not found", id)}
}

// tooMany refuses a task past one of the extension's limits, with the
// code middleware.RateLimit uses for a request over its limit.
func tooMany(format string, args ...any) *jsonrpc.Error {
	return &jsonrpc.Error{Code: -32000, Message: fmt.Sprintf(format, args...)}
}

// missingCapability is the protocol's error for a request that needs the
// client to declare the tasks extension.
func missingCapability(message string) *jsonrpc.Error {
	data, _ := json.Marshal(map[string]any{
		"requiredCapabilities": map[string]any{"extensions": map[string]any{ExtensionID: map[string]any{}}},
	})
	return &jsonrpc.Error{Code: mcp.CodeMissingRequiredClientCapabilities, Message: message, Data: data}
}
