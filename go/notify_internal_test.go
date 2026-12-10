package fastmcp

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A request can reach the placeholder only in the instant between its
// add and its remove, so the handlers are called directly.
func TestThePlaceholderAnswersAsUnknown(t *testing.T) {
	t.Parallel()
	_, toolErr := sentinelTool(t.Context(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: listChangedSentinel}})
	_, promptErr := sentinelPrompt(t.Context(), &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Name: listChangedSentinel}})
	_, resourceErr := sentinelResource(t.Context(), &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: listChangedSentinel}})

	if toolErr == nil || promptErr == nil || resourceErr == nil {
		t.Fatalf("got %v, %v, %v", toolErr, promptErr, resourceErr)
	}
}
