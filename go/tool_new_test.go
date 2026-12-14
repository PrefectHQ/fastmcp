package fastmcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// oneTool is a transform that serves one tool of its own.
type oneTool struct {
	fastmcp.BaseTransform
	tool fastmcp.Tool
}

func (s oneTool) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	return append(tools, s.tool.Definition), nil
}

func (s oneTool) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if name == s.tool.Definition.Name {
		return s.tool, true
	}
	return next(ctx, name)
}

type point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

func TestNewToolServesLikeARegisteredTool(t *testing.T) {
	t.Parallel()
	tool := fastmcp.NewTool("double", func(_ context.Context, p point) (point, error) {
		if p.X < 0 {
			return point{}, errors.New("negative")
		}
		return point{p.X * 2, p.Y * 2}, nil
	}, fastmcp.Description("Double a point."))
	s := fastmcp.New("tools")
	s.AddTransform(oneTool{tool: tool})
	cs := connect(t, s)

	ok := callTool(t, cs, "double", map[string]int{"x": 1, "y": 2})
	failed := callTool(t, cs, "double", map[string]int{"x": -1, "y": 2})
	invalid := callTool(t, cs, "double", map[string]string{"x": "one"})

	if tool.Definition.OutputSchema == nil || textOf(t, ok) != `{"x":2,"y":4}` ||
		textOf(t, failed) != "Error calling tool 'double': negative" || !strings.HasPrefix(textOf(t, invalid), "invalid arguments") {
		t.Fatalf("ok %q, failed %q, invalid %q", textOf(t, ok), textOf(t, failed), textOf(t, invalid))
	}
}

func TestNewToolOutsideARequestHasNoRequest(t *testing.T) {
	t.Parallel()
	tool := fastmcp.NewTool("noop", func(context.Context, struct{}) (string, error) { return "", nil })

	_, err := tool.Call(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "noop"}})

	if !errors.Is(err, fastmcp.ErrNoRequest) {
		t.Fatalf("got %v", err)
	}
}

func TestNewToolPanicsOnWhatItCannotServe(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, struct{}) (string, error) { return "", nil }
	cases := map[string]func(){
		"auth":          func() { fastmcp.NewTool("t", noop, fastmcp.Authorize(fastmcp.RequireScopes("a"))) },
		"ui":            func() { fastmcp.NewTool("t", noop, fastmcp.UI("ui://page")) },
		"timeout":       func() { fastmcp.NewTool("t", noop, fastmcp.Timeout(-time.Second)) },
		"input schema":  func() { fastmcp.NewTool("t", func(context.Context, chan int) (string, error) { return "", nil }) },
		"not an object": func() { fastmcp.NewTool("t", noop, fastmcp.InputSchema(&jsonschema.Schema{Type: "string"})) },
		"output schema": func() {
			fastmcp.NewTool("t", func(context.Context, struct{}) (chan int, error) { return nil, nil })
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			build()
		})
	}
}
