package fastmcp_test

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func TestCallToolCallsAToolOfTheSameServer(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("calls")
	addComponents(s)
	fastmcp.AddTool(s, "outer", func(ctx context.Context, in struct {
		Target string `json:"target"`
		Args   any    `json:"args,omitempty"`
	},
	) (string, error) {
		return describe(fastmcp.CallTool(ctx, in.Target, in.Args)), nil
	})
	cs := connect(t, s)

	cases := map[string]struct {
		args map[string]any
		want string
	}{
		"with arguments": {map[string]any{"target": "add", "args": map[string]int{"a": 2}}, "++"},
		"without":        {map[string]any{"target": "add"}, `error: invalid arguments: "a" is required`},
		"unknown":        {map[string]any{"target": "missing"}, "not found"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := textOf(t, callTool(t, cs, "outer", c.args)); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// describe returns the text of a call's result, or what its error says.
func describe(res *mcp.CallToolResult, err error) string {
	if errors.Is(err, fastmcp.ErrNotFound) {
		return "not found"
	}
	if err != nil {
		return "error: " + err.Error()
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	return text.Text
}

func TestCallToolRefusesArgumentsThatDoNotMarshal(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("calls")
	fastmcp.AddTool(s, "outer", func(ctx context.Context, _ struct{}) (string, error) {
		_, err := fastmcp.CallTool(ctx, "x", func() {})
		return err.Error(), nil
	})

	got := textOf(t, callTool(t, connect(t, s), "outer", nil))

	if want := `fastmcp: CallTool "x": arguments: json: unsupported type: func()`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
