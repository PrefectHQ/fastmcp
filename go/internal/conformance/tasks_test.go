package conformance_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/internal/conformance"
)

// startedServer returns the conformance server, started, so its tasks
// extension runs tasks; it shuts down when the test ends.
func startedServer(t *testing.T) *fastmcp.Server {
	t.Helper()
	s := conformance.New()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

// answerAll answers every form elicitation with every field of its
// schema set to "yes", as the tasks scenarios answer.
func answerAll(_ context.Context, _ string, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	content := map[string]any{}
	schema, _ := params.RequestedSchema.(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	for field := range properties {
		content[field] = "yes"
	}
	return &mcp.ElicitResult{Action: "accept", Content: content}, nil
}

func TestTaskToolsReturnWhatTheTasksScenariosExpect(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		tool string
		args map[string]any
		want string
	}{
		"greet":          {"greet", map[string]any{"name": "Ada"}, "text: Hello, Ada!"},
		"slow, default":  {"slow_compute", map[string]any{"label": "x"}, "text: Computed x after 1 seconds"},
		"slow, quick":    {"slow_compute", map[string]any{"seconds": 0.5}, "text: Computed  after 0.5 seconds"},
		"failing job":    {"failing_job", nil, "error text: This job intentionally fails for testing"},
		"protocol error": {"protocol_error_job", nil, "error text: Protocol-level failure for testing"},
		"confirm delete": {"confirm_delete", map[string]any{"filename": "a.txt"}, "text: Deleted a.txt: yes"},
		"multi input":    {"multi_input", nil, "text: Answers: yes, yes"},
		"tool with task": {"test_tool_with_task", nil, "text: Task completed for yes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := fastmcptest.Connect(t, startedServer(t), client.WithElicitationHandler(answerAll))

				res, err := c.CallToolRaw(t.Context(), tc.tool, tc.args)
				if err != nil {
					t.Fatal(err)
				}

				got := describe(res.Content)
				if res.IsError {
					got = "error " + got
				}
				if got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			})
		})
	}
}

func TestCancellingAWaitingTaskToolEndsIt(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]any{"slow_compute": {"seconds": 60}, "failing_job": nil}
	for tool, args := range cases {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := fastmcptest.Connect(t, startedServer(t))
				task, err := c.CallToolTask(t.Context(), tool, args)
				if err != nil {
					t.Fatal(err)
				}
				// Wait for the task to be blocked in its wait, so the
				// cancel ends the wait.
				synctest.Wait()

				if err = task.Cancel(t.Context()); err != nil {
					t.Fatal(err)
				}
				got, err := task.Wait(t.Context(), "")

				if err != nil || got.Status != "cancelled" {
					t.Fatalf("got %+v, %v", got, err)
				}
			})
		})
	}
}
