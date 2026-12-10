package fastmcp_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

func confirmRequest() mcp.InputRequestMap {
	return mcp.InputRequestMap{"confirm": &mcp.ElicitParams{
		Message: "Sure?",
		RequestedSchema: &jsonschema.Schema{
			Type:       "object",
			Properties: map[string]*jsonschema.Schema{"yes": {Type: "boolean"}},
		},
	}}
}

// askOnce returns a tool handler that asks for input in its first round,
// in the way ask chooses, and returns "done" in every later round.
func askOnce(ask func() (*fastmcp.ToolResult, error)) func(context.Context, addArgs) (*fastmcp.ToolResult, error) {
	var calls atomic.Int32
	return func(context.Context, addArgs) (*fastmcp.ToolResult, error) {
		if calls.Add(1) == 1 {
			return ask()
		}
		return &fastmcp.ToolResult{Content: []mcp.Content{fastmcp.Text("done")}}, nil
	}
}

func askWithError() (*fastmcp.ToolResult, error) {
	return nil, fastmcp.NeedInput(confirmRequest())
}

func askWithResult() (*fastmcp.ToolResult, error) {
	return &fastmcp.ToolResult{InputRequests: confirmRequest()}, nil
}

func accept(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}, nil
}

// connectWith connects a raw SDK client built with opts.
func connectWith(t *testing.T, s *fastmcp.Server, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, opts)
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestAskingForInputEndsTheRound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ask  func() (*fastmcp.ToolResult, error)
	}{
		{"NeedInput error", askWithError},
		{"raw result with input requests", askWithResult},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("rounds")
			fastmcp.AddTool(s, "ask", askOnce(tt.ask))
			manual := &mcp.ClientOptions{
				MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
				Capabilities:   &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}},
			}
			cs := connectWith(t, s, manual)

			res := callTool(t, cs, "ask", map[string]any{"a": 1})

			if !res.NeedsInput() || res.RequestState == "" || len(res.Content) != 0 {
				t.Fatalf("got %s", wireJSON(t, res))
			}
		})
	}
}

func TestRetryWithSealedStateRunsTheNextRound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ask  func() (*fastmcp.ToolResult, error)
	}{
		{"NeedInput error", askWithError},
		{"raw result with input requests", askWithResult},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("rounds")
			fastmcp.AddTool(s, "ask", askOnce(tt.ask))
			cs := connectWith(t, s, &mcp.ClientOptions{ElicitationHandler: accept})

			res := callTool(t, cs, "ask", map[string]any{"a": 1})

			if got := resultJSON(t, res); got != `{"content":[{"type":"text","text":"done"}]}` {
				t.Fatalf("got %s", got)
			}
		})
	}
}

func TestRetryWithForgedStateIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("rounds")
	fastmcp.AddTool(s, "ask", askOnce(askWithError))
	cs := connect(t, s)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "ask", Arguments: map[string]any{"a": 1}, RequestState: "forged",
	})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}

func TestRawResultWithRequestStateIsRefused(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("rounds")
	fastmcp.AddTool(s, "state", func(context.Context, struct{}) (*fastmcp.ToolResult, error) {
		return &fastmcp.ToolResult{InputRequests: confirmRequest(), RequestState: "mine"}, nil
	})
	cs := connect(t, s)

	_, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "state"})

	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	want := `fastmcp: tool "state" set RequestState on its result; keep round state with fastmcp.SetState`
	if !ok || rpcErr.Code != jsonrpc.CodeInternalError || rpcErr.Message != want {
		t.Fatalf("got %v", err)
	}
}
