package conformance

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/tasks"
)

// tasksExtension runs the tools of addTaskTools as tasks, with the modes
// the tasks-* scenarios expect of each, as Python FastMCP's conformance
// server registers them.
func tasksExtension() fastmcp.ServerOption {
	return fastmcp.WithExtension(tasks.New(
		tasks.Tool("slow_compute", tasks.Optional),
		tasks.Tool("failing_job", tasks.Required),
		tasks.Tool("protocol_error_job", tasks.Optional),
		tasks.Tool("confirm_delete", tasks.Optional),
		tasks.Tool("multi_input", tasks.Optional),
		tasks.Tool("test_tool_with_task", tasks.Required),
	))
}

type greetArgs struct {
	Name string `json:"name"`
}

type computeArgs struct {
	Seconds *float64 `json:"seconds,omitempty"`
	Label   string   `json:"label,omitempty"`
}

type deleteArgs struct {
	Filename string `json:"filename"`
}

type confirmation struct {
	Confirmation string `json:"confirmation"`
}

type userName struct {
	Name string `json:"name"`
}

// addTaskTools adds the tools the tasks-* scenarios call.
func addTaskTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "greet", func(_ context.Context, in greetArgs) (string, error) {
		return "Hello, " + in.Name + "!", nil
	}, fastmcp.Description("A tool that never runs as a task."))
	fastmcp.AddTool(s, "slow_compute", func(ctx context.Context, in computeArgs) (string, error) {
		seconds := 1.0
		if in.Seconds != nil {
			seconds = *in.Seconds
		}
		if err := wait(ctx, time.Duration(seconds*float64(time.Second))); err != nil {
			return "", err
		}
		return fmt.Sprintf("Computed %s after %s seconds", in.Label, strconv.FormatFloat(seconds, 'f', -1, 64)), nil
	}, fastmcp.Description("Waits for seconds, so a cancel can land while it runs."))
	fastmcp.AddTool(s, "failing_job", func(ctx context.Context, _ none) (string, error) {
		if err := wait(ctx, time.Second); err != nil {
			return "", err
		}
		return "", fastmcp.Errorf("This job intentionally fails for testing")
	}, fastmcp.Description("Completes with a tool error."))
	fastmcp.AddTool(s, "protocol_error_job", func(context.Context, none) (string, error) {
		return "", &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Protocol-level failure for testing"}
	}, fastmcp.Description("Fails with a protocol error."))
	fastmcp.AddTool(s, "confirm_delete", func(ctx context.Context, in deleteArgs) (string, error) {
		answer, err := fastmcp.Elicit[confirmation](ctx, "confirm", fmt.Sprintf("Confirm deletion of %s?", in.Filename))
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Deleted %s: %s", in.Filename, answer.Value.Confirmation), nil
	}, fastmcp.Description("Waits for one answer before it deletes the file."))
	fastmcp.AddTool(s, "multi_input", func(ctx context.Context, _ none) (string, error) {
		first, firstOK := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "first")
		second, secondOK := fastmcp.InputResponse[*mcp.ElicitResult](ctx, "second")
		if !firstOK || !secondOK {
			return "", fastmcp.NeedInput(mcp.InputRequestMap{
				"first":  askFor("First question?", "first"),
				"second": askFor("Second question?", "second"),
			})
		}
		return fmt.Sprintf("Answers: %v, %v", first.Content["first"], second.Content["second"]), nil
	}, fastmcp.Description("Waits for answers to two questions asked at once."))
	fastmcp.AddTool(s, "test_tool_with_task", func(ctx context.Context, _ none) (string, error) {
		answer, err := fastmcp.Elicit[userName](ctx, "user_name", "What is your name?")
		if err != nil {
			return "", err
		}
		return "Task completed for " + answer.Value.Name, nil
	}, fastmcp.Description("Asks for a name, then runs as a task."))
}

// askFor is a form elicitation of one string field.
func askFor(message, field string) *mcp.ElicitParams {
	return &mcp.ElicitParams{Message: message, RequestedSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{field: map[string]any{"type": "string"}},
		"required":   []string{field},
	}}
}

// wait waits for d, or returns ctx's error when ctx ends first.
func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
