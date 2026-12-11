package client_test

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

func TestCallToolAsUnwrapsMarkedResult(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	addTool(s, "wrapped", returns(&mcp.CallToolResult{
		Content:           text("3"),
		StructuredContent: map[string]any{"result": 3},
		Meta:              mcp.Meta{"fastmcp": map[string]any{"wrap_result": true}},
	}))

	got, err := client.CallToolAs[int](t.Context(), connect(t, s), "wrapped", nil)

	if err != nil || got != 3 {
		t.Fatalf("got %d, %v", got, err)
	}
}

func TestCallToolAsRejectsMalformedWrappedResults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		structured any
		message    string
	}{
		{"not an object", 3, "without an object"},
		{"missing result", map[string]any{"other": 3}, "without a result"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("tools")
			addTool(s, "wrapped", returns(&mcp.CallToolResult{
				Content:           text("3"),
				StructuredContent: tc.structured,
				Meta:              mcp.Meta{"fastmcp": map[string]any{"wrap_result": true}},
			}))

			_, err := client.CallToolAs[int](t.Context(), connect(t, s), "wrapped", nil)

			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestCallToolAsKeepsAnUnmarkedResultObject(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("tools")
	addTool(s, "object", returns(&mcp.CallToolResult{
		Content:           text(`{"result":3}`),
		StructuredContent: map[string]any{"result": 3},
	}))

	got, err := client.CallToolAs[struct {
		Result int `json:"result"`
	}](t.Context(), connect(t, s), "object", nil)

	if err != nil || got.Result != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
}
