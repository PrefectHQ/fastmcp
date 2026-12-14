package tasks_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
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

func shadowingServer(t *testing.T, options ...tasks.Option) *fastmcp.Server {
	t.Helper()
	return serve(t, tasks.New(options...), func(s *fastmcp.Server) {
		fastmcp.AddTool(s, "ship", func(context.Context, struct{}) (string, error) { return "sent", nil })
		fastmcp.AddTool(s, "deliver", func(context.Context, struct{}) (string, error) { return "shadowed", nil })
		s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"ship": {Name: "send"}}))
		s.AddTransform(transform.Tools(map[string]transform.ToolConfig{"send": {Name: "deliver"}}))
	})
}

func TestARequiredToolKeepsItsModeWhenItTakesAnOptionalToolsName(t *testing.T) {
	t.Parallel()
	s := shadowingServer(t, tasks.Tool("ship", tasks.Required), tasks.Tool("deliver", tasks.Optional))
	cs := rawClient(t, s, false)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "deliver", Arguments: map[string]any{}})

	if code(err) != -32021 {
		t.Fatalf("got %v, want missing capability", err)
	}
}

func TestAReusedNameDoesNotGiveTheNewToolTheOldToolsMode(t *testing.T) {
	t.Parallel()
	cs := rawClient(t, shadowingServer(t, tasks.Tool("deliver", tasks.Required)), false)

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "deliver", Arguments: map[string]any{}})

	if err != nil || text(t, res) != "sent" {
		t.Fatalf("got %v, %v", res, err)
	}
}

func advertisedModes(t *testing.T, s *fastmcp.Server) map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, rpcRequest(t, "http://localhost/mcp", "tools/list", map[string]any{}))
	return executions([]map[string]any{rpcResult(t, response.Body.Bytes())})
}

func TestTheListAdvertisesTheModeOfTheToolThatAnswers(t *testing.T) {
	t.Parallel()
	s := shadowingServer(t, tasks.Tool("ship", tasks.Required), tasks.Tool("deliver", tasks.Optional))
	found := advertisedModes(t, s)

	want := map[string]any{"deliver": map[string]any{"taskSupport": "required"}}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("got %v, want %v", found, want)
	}
}

func TestRemovingTheRenamedToolRestoresTheShadowedToolsMode(t *testing.T) {
	t.Parallel()
	s := shadowingServer(t, tasks.Tool("ship", tasks.Required), tasks.Tool("deliver", tasks.Optional))
	s.RemoveTool("ship")
	found := advertisedModes(t, s)
	cs := rawClient(t, s, false)

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "deliver", Arguments: map[string]any{}})

	want := map[string]any{"deliver": map[string]any{"taskSupport": "optional"}}
	if !reflect.DeepEqual(found, want) {
		t.Errorf("got %v, want %v", found, want)
	}
	if err != nil || text(t, res) != "shadowed" {
		t.Fatalf("got %v, %v", res, err)
	}
}
