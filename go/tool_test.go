package fastmcp_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// callTool calls a tool and fails the test on a protocol error.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// wireJSON marshals v, so a test can compare what went over the wire.
func wireJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// resultJSON marshals the parts of a tool result that a tool controls. The
// SDK adds _meta and resultType to every result.
func resultJSON(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	return wireJSON(t, struct {
		Content           []mcp.Content `json:"content"`
		StructuredContent any           `json:"structuredContent,omitempty"`
		IsError           bool          `json:"isError,omitempty"`
	}{res.Content, res.StructuredContent, res.IsError})
}

// listedTool returns the tool with the given name from tools/list.
func listedTool(t *testing.T, cs *mcp.ClientSession, name string) *mcp.Tool {
	t.Helper()
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("no tool %q in %v", name, list.Tools)
	return nil
}

type addArgs struct {
	A int `json:"a"`
	B int `json:"b" default:"2"`
}

type sum struct {
	Sum int `json:"sum"`
}

func greet(context.Context, addArgs) (string, error) {
	return "hello", nil
}

func TestStringResultIsWrappedStructuredContentAndText(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "greet", greet)
	cs := connect(t, s)

	res := callTool(t, cs, "greet", map[string]any{"a": 1})

	if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"hello"}],"structuredContent":{"result":"hello"}}` {
		t.Fatalf("got %s", got)
	}
	if got := wireJSON(t, res.Meta["fastmcp"]); got != `{"wrap_result":true}` {
		t.Fatalf("meta %s", got)
	}
}

func TestStringResultAdvertisesWrappedOutputSchema(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "greet", greet)
	cs := connect(t, s)

	tool := listedTool(t, cs, "greet")

	want := `{"properties":{"result":{"type":"string"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true}`
	if got := wireJSON(t, tool.OutputSchema); got != want {
		t.Fatalf("got %s", got)
	}
}

func add(_ context.Context, in addArgs) (sum, error) {
	return sum{Sum: in.A + in.B}, nil
}

func TestStructResultIsStructuredContentAndJSONText(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "add", add)
	cs := connect(t, s)

	res := callTool(t, cs, "add", map[string]any{"a": 1})

	want := `{"content":[{"type":"text","text":"{\"sum\":3}"}],"structuredContent":{"sum":3}}`
	if got := resultJSON(t, res); got != want {
		t.Fatalf("got %s", got)
	}
}

func TestStructResultAdvertisesItsOutputSchema(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "add", add)
	cs := connect(t, s)

	tool := listedTool(t, cs, "add")

	want := `{"additionalProperties":false,"properties":{"sum":{"type":"integer"}},"required":["sum"],"type":"object"}`
	if got := wireJSON(t, tool.OutputSchema); got != want {
		t.Fatalf("got %s", got)
	}
}

func TestPrimitiveResultIsWrappedStructuredContent(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "count", func(context.Context, struct{}) (int, error) { return 42, nil })
	cs := connect(t, s)

	res := callTool(t, cs, "count", nil)

	want := `{"content":[{"type":"text","text":"42"}],"structuredContent":{"result":42}}`
	if got := resultJSON(t, res); got != want {
		t.Fatalf("got %s", got)
	}
	if got := wireJSON(t, res.Meta["fastmcp"]); got != `{"wrap_result":true}` {
		t.Fatalf("meta %s", got)
	}
}

func TestPrimitiveResultAdvertisesItsOutputSchema(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "count", func(context.Context, struct{}) (int, error) { return 42, nil })
	cs := connect(t, s)

	tool := listedTool(t, cs, "count")

	want := `{"properties":{"result":{"type":"integer"}},"required":["result"],"type":"object","x-fastmcp-wrap-result":true}`
	if got := wireJSON(t, tool.OutputSchema); got != want {
		t.Fatalf("got %s", got)
	}
}

// addContentTools registers one tool for each way a tool can return
// content blocks.
func addContentTools(s *fastmcp.Server) {
	fastmcp.AddTool(s, "content", func(context.Context, struct{}) (mcp.Content, error) {
		return fastmcp.Image([]byte("png"), "image/png"), nil
	})
	fastmcp.AddTool(s, "nil-content", func(context.Context, struct{}) (mcp.Content, error) {
		return nil, nil
	})
	fastmcp.AddTool(s, "text-content", func(context.Context, struct{}) (*mcp.TextContent, error) {
		return fastmcp.Text("plain"), nil
	})
	fastmcp.AddTool(s, "content-list", func(context.Context, struct{}) ([]mcp.Content, error) {
		return []mcp.Content{fastmcp.Text("one"), fastmcp.Audio([]byte("wav"), "audio/wav")}, nil
	})
	fastmcp.AddTool(s, "nil-content-list", func(context.Context, struct{}) ([]mcp.Content, error) {
		return nil, nil
	})
}

func TestContentResultsAreContentBlocks(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	addContentTools(s)
	cs := connect(t, s)

	tests := []struct {
		tool, want string
	}{
		{"content", `{"content":[{"type":"image","mimeType":"image/png","data":"cG5n"}]}`},
		{"nil-content", `{"content":[]}`},
		{"text-content", `{"content":[{"type":"text","text":"plain"}]}`},
		{"content-list", `{"content":[{"type":"text","text":"one"},{"type":"audio","mimeType":"audio/wav","data":"d2F2"}]}`},
		{"nil-content-list", `{"content":[]}`},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			t.Parallel()
			res := callTool(t, cs, tt.tool, nil)
			if got := resultJSON(t, res); got != tt.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestContentResultHasNoOutputSchema(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	addContentTools(s)
	cs := connect(t, s)

	tool := listedTool(t, cs, "content-list")

	if tool.OutputSchema != nil {
		t.Fatalf("got %v", tool.OutputSchema)
	}
}

func TestToolResultPassesThrough(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "raw", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{
			Meta:              mcp.Meta{"k": "v"},
			Content:           []mcp.Content{fastmcp.Text("partial")},
			StructuredContent: map[string]any{"done": false},
			IsError:           true,
		}, nil
	})
	cs := connect(t, s)

	res := callTool(t, cs, "raw", nil)

	want := `{"content":[{"type":"text","text":"partial"}],"structuredContent":{"done":false},"isError":true}`
	if got := resultJSON(t, res); got != want || res.Meta["k"] != "v" {
		t.Fatalf("got %s", got)
	}
}

func TestNilToolResultIsEmpty(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	fastmcp.AddTool(s, "raw", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return nil, nil
	})
	cs := connect(t, s)

	res := callTool(t, cs, "raw", nil)

	if got := resultJSON(t, res); got != `{"content":[]}` {
		t.Fatalf("got %s", got)
	}
}
