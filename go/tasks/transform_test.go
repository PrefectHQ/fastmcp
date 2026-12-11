package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/tasks"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// renamingServer returns a started server whose transforms rename its
// Required tool "report" to "rep", and remote's Optional tools "far",
// whose provider forbids tasks, to "faraway", and "near" to "nearby", with
// the task modes given under the names before the rename.
func renamingServer(t *testing.T) *fastmcp.Server {
	t.Helper()
	ext := tasks.New(tasks.Tool("report", tasks.Required), tasks.Tool("far", tasks.Optional), tasks.Tool("near", tasks.Optional))
	s := fastmcp.New("renaming", fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithExtension(ext))
	fastmcp.AddTool(s, "report", func(context.Context, struct{}) (string, error) { return "reported", nil })
	s.AddProvider(remote{})
	s.AddTransform(transform.Tools(map[string]transform.ToolConfig{
		"report": {Name: "rep"}, "far": {Name: "faraway"}, "near": {Name: "nearby"},
	}))
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func TestATaskModeFollowsItsToolThroughATransformInTheList(t *testing.T) {
	t.Parallel()
	found := executions(listedTools(t, renamingServer(t)))

	want := map[string]any{"rep": map[string]any{"taskSupport": "required"}, "nearby": map[string]any{"taskSupport": "optional"}}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("got %v, want %v", found, want)
	}
}

func TestARenamedRequiredToolNeedsTheExtension(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, renamingServer(t), false)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "rep", Arguments: map[string]any{}})

	if code(err) != -32021 {
		t.Fatalf("got %v", err)
	}
}

func TestARenamedRequiredToolRunsAsATask(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, renamingServer(t))

	task, err := c.CallToolTask(t.Context(), "rep", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := task.Result(t.Context())

	if err != nil || text(t, res) != "reported" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestARenamedToolWhoseProviderForbidsTasksRunsAtOnce(t *testing.T) {
	t.Parallel()
	c := fastmcptest.Connect(t, renamingServer(t))

	_, farErr := c.CallToolTask(t.Context(), "faraway", map[string]any{})
	near, nearErr := c.CallToolTask(t.Context(), "nearby", map[string]any{})

	if !errors.Is(farErr, client.ErrNotATask) || nearErr != nil || near == nil {
		t.Fatalf("faraway %v, nearby %v %v", farErr, near, nearErr)
	}
}
