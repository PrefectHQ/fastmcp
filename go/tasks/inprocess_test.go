package tasks_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/tasks"
	"github.com/prefectlabs/fastmcp-go/transform"
)

// inProcessServer returns a started server with a tool "deploy" in mode,
// a tool "outer" that calls the tool target in process and answers with
// its text or its error, and the transforms given.
func inProcessServer(t *testing.T, mode tasks.Mode, target string, transforms ...fastmcp.Transform) *fastmcp.Server {
	t.Helper()
	ext := tasks.New(tasks.Tool("deploy", mode))
	s := fastmcp.New("inprocess", fastmcp.WithLogger(slog.New(slog.DiscardHandler)), fastmcp.WithExtension(ext))
	fastmcp.AddTool(s, "deploy", func(context.Context, struct{}) (string, error) { return "deployed", nil })
	fastmcp.AddTool(s, "outer", func(ctx context.Context, _ struct{}) (string, error) {
		res, err := fastmcp.CallTool(ctx, target, nil)
		if err != nil {
			return err.Error(), nil //nolint:nilerr // the test reads the inner call's error as the outer tool's text
		}
		text, _ := res.Content[0].(*mcp.TextContent)
		return text.Text, nil
	})
	for _, tr := range transforms {
		s.AddTransform(tr)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

const refusal = " only runs as a background task, which the client has to request by calling it directly."

func TestAToolCalledInProcessNeverBecomesATask(t *testing.T) {
	t.Parallel()
	rename := transform.Tools(map[string]transform.ToolConfig{"deploy": {Name: "ship"}})
	cases := map[string]struct {
		mode       tasks.Mode
		target     string
		transforms []fastmcp.Transform
		want       string
	}{
		"an Optional tool runs at once":          {tasks.Optional, "deploy", nil, "deployed"},
		"a renamed Optional tool runs at once":   {tasks.Optional, "ship", []fastmcp.Transform{rename}, "deployed"},
		"a Required tool is refused":             {tasks.Required, "deploy", nil, `Tool "deploy"` + refusal},
		"a renamed Required tool is refused":     {tasks.Required, "ship", []fastmcp.Transform{rename}, `Tool "ship"` + refusal},
		"a Forbidden tool runs at once, as ever": {tasks.Forbidden, "deploy", nil, "deployed"},
		"an unknown tool answers as unknown":     {tasks.Required, "nope", nil, `not found: unknown tool "nope"`},
		"a hidden Required tool answers unknown": {tasks.Required, "deploy", []fastmcp.Transform{rename}, `not found: unknown tool "deploy"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cs := rawClient(t, inProcessServer(t, tc.mode, tc.target, tc.transforms...), true)

			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "outer", Arguments: map[string]any{}})

			if err != nil || res.IsError || text(t, res) != tc.want {
				t.Fatalf("got %q, %v", text(t, res), err)
			}
		})
	}
}

func TestARequiredToolCalledThroughASearchIsRefused(t *testing.T) {
	t.Parallel()
	s := inProcessServer(t, tasks.Required, "deploy", transform.RegexSearch(transform.SearchOptions{}))
	cs := rawClient(t, s, true)

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{"name": "deploy"}})
	if err != nil {
		t.Fatal(err)
	}

	if !res.IsError || text(t, res) != `Tool "deploy"`+refusal {
		t.Fatalf("got %q", text(t, res))
	}
}
