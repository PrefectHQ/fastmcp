//go:build interop

package interop_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type resultShapeView struct {
	Content           []mcp.Content `json:"content"`
	StructuredContent any           `json:"structuredContent"`
	Meta              mcp.Meta      `json:"meta"`
	Wrap              bool          `json:"wrap"`
}

func resultShapeServer() *fastmcp.Server {
	s := fastmcp.New("results")
	fastmcp.AddTool(s, "text", func(context.Context, struct{}) (string, error) { return "hello", nil })
	fastmcp.AddTool(s, "boolean", func(context.Context, struct{}) (bool, error) { return true, nil })
	fastmcp.AddTool(s, "number", func(context.Context, struct{}) (int, error) { return 42, nil })
	fastmcp.AddTool(s, "array", func(context.Context, struct{}) ([]string, error) { return []string{"a", "b"}, nil })
	fastmcp.AddTool(s, "nullable", func(context.Context, struct{}) (*int, error) { return nil, nil })
	fastmcp.AddTool(s, "object_result", func(context.Context, struct{}) (map[string]int, error) {
		return map[string]int{"count": 2}, nil
	})
	return s
}

func TestToolResultShapesMatchPython(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(timeout(t), "uv", "run", "--quiet", "--script", "testdata/result_wrapping_python.py")
	cmd.Stderr = t.Output()
	python, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	err = json.Unmarshal(python, &want)
	if err != nil {
		t.Fatal(err)
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "interop", Version: "0"}, nil)
	cs, err := client.Connect(t.Context(), resultShapeServer().InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, tool := range listed.Tools {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name})
		if err != nil {
			t.Fatal(err)
		}
		view := resultShapeView{Content: res.Content, StructuredContent: res.StructuredContent}
		if fastmcpMeta := res.Meta["fastmcp"]; fastmcpMeta != nil {
			view.Meta = mcp.Meta{"fastmcp": fastmcpMeta}
		}
		if output, ok := tool.OutputSchema.(map[string]any); ok {
			view.Wrap = output["x-fastmcp-wrap-result"] == true
		}
		raw, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		got[tool.Name] = decoded
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("Go results\n%s\nPython results\n%s", g, w)
	}
}
