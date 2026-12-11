package fastmcp_test

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// askingServer has a tool, a resource, and a prompt that each return
// NeedInput(requests) next to a value, which must never reach the client.
func askingServer(requests mcp.InputRequestMap) *fastmcp.Server {
	s := fastmcp.New("asking", quiet(), withTestStateKey())
	fastmcp.AddTool(s, "ask", func(context.Context, struct{}) (string, error) {
		return "partial", fastmcp.NeedInput(requests)
	})
	fastmcp.AddResource(s, "ask://fixed", func(context.Context) (string, error) {
		return "partial", fastmcp.NeedInput(requests)
	})
	fastmcp.AddPrompt(s, "ask", func(context.Context, struct{}) (string, error) {
		return "partial", fastmcp.NeedInput(requests)
	})
	return s
}

// askCalls makes the same request of each kind of component on
// askingServer.
var askCalls = []struct {
	name string
	call func(context.Context, *mcp.ClientSession) error
}{
	{"tool", func(ctx context.Context, cs *mcp.ClientSession) error {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "ask"})
		return err
	}},
	{"resource", func(ctx context.Context, cs *mcp.ClientSession) error {
		_, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ask://fixed"})
		return err
	}},
	{"prompt", func(ctx context.Context, cs *mcp.ClientSession) error {
		_, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "ask"})
		return err
	}},
}

func TestNeedInputWithNoRequestsIsAnInternalError(t *testing.T) {
	t.Parallel()
	for _, requests := range []mcp.InputRequestMap{nil, {}} {
		for _, tt := range askCalls {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				cs := connectWith(t, askingServer(requests), &mcp.ClientOptions{ElicitationHandler: accept})

				err := tt.call(t.Context(), cs)

				rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
				if !ok || rpcErr.Code != jsonrpc.CodeInternalError ||
					rpcErr.Message != "fastmcp: NeedInput was called with no input requests" {
					t.Fatalf("got %v", err)
				}
			})
		}
	}
}

// Sampling and roots are deprecated in 2026-07-28, but a server can still
// ask a client that declares them.
//
//nolint:staticcheck // SA1019: see above
func TestInputRequestNeedsTheClientCapability(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		request    mcp.InputRequest
		capability string
	}{
		{"elicitation", confirmRequest()["confirm"], "elicitation"},
		{"sampling", &mcp.CreateMessageParams{MaxTokens: 5}, "sampling"},
		{"sampling with tools", &mcp.CreateMessageWithToolsParams{MaxTokens: 5}, "sampling"},
		{"roots", &mcp.ListRootsParams{}, "roots"},
	}
	for _, tt := range tests {
		for _, call := range askCalls {
			t.Run(tt.name+"/"+call.name, func(t *testing.T) {
				t.Parallel()
				s := askingServer(mcp.InputRequestMap{"q": tt.request})
				// Without handlers, the client declares no capabilities.
				cs := connectWith(t, s, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})

				err := call.call(t.Context(), cs)

				rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
				wantMessage := "fastmcp: the request needs the client's " + tt.capability + " capability, which the client did not declare"
				wantData := `{"requiredCapabilities":{"` + tt.capability + `":{}}}`
				if !ok || rpcErr.Code != mcp.CodeMissingRequiredClientCapabilities ||
					rpcErr.Message != wantMessage || string(rpcErr.Data) != wantData {
					t.Fatalf("got %v %s", err, rpcErr.Data)
				}
			})
		}
	}
}

func TestClientCapabilitiesReportsWhatTheClientDeclared(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("caps")
	fastmcp.AddTool(s, "caps", func(ctx context.Context, _ struct{}) (string, error) {
		caps := fastmcp.ClientCapabilities(ctx)
		return wireCaps(caps), nil
	})
	cs := connectWith(t, s, &mcp.ClientOptions{ElicitationHandler: accept})

	res := callTool(t, cs, "caps", nil)

	if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"elicitation"}],"structuredContent":{"result":"elicitation"}}` {
		t.Fatalf("got %s", got)
	}
}

func TestClientCapabilitiesOutsideARequestIsEmpty(t *testing.T) {
	t.Parallel()

	got := fastmcp.ClientCapabilities(t.Context())

	if wireCaps(got) != "" {
		t.Fatalf("got %+v", got)
	}
}

// wireCaps names the input capabilities caps declares.
func wireCaps(caps *mcp.ClientCapabilities) string {
	if caps.Elicitation != nil {
		return "elicitation"
	}
	return ""
}
