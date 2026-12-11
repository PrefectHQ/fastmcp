package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// askingBackend asks for input on a call without requestState, with the
// plain state "backend-state", and returns the state it gets back.
type askingBackend struct{ BaseMiddleware }

func (askingBackend) OnCallTool(_ context.Context, req *mcp.CallToolRequest, _ CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if req.Params.RequestState == "" {
		return &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{"ok": &mcp.ElicitParams{Message: "OK?", RequestedSchema: map[string]any{"type": "object"}}},
			RequestState:  "backend-state",
		}, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: req.Params.RequestState}}}, nil
}

// askingProxy returns a front server and a proxy provider whose backend
// is an askingBackend with the tool "ask".
func askingProxy() (*Server, *ProxyProvider) {
	backend := New("backend", WithMiddleware(askingBackend{}))
	AddTool(backend, "ask", func(context.Context, struct{}) (string, error) { return "unreached", nil })
	return New("front", WithStateKey(testSecret)), NewProxyProvider(ProxyTransport(backend.InMemory()))
}

// callAs calls the tool "ask" through p as the caller with token, on the
// front server s, with requestState state.
func callAs(t *testing.T, s *Server, p *ProxyProvider, token *VerifiedToken, state string) (*mcp.CallToolResult, error) {
	t.Helper()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Name:           "ask",
		Arguments:      json.RawMessage(`{}`),
		RequestState:   state,
		InputResponses: mcp.InputResponseMap{"ok": &mcp.ElicitResult{Action: "accept"}},
	}}
	ctx := withRequest(as(t.Context(), token), &request{server: s, src: newLiveSource("tools/call", req)})
	res, _, err := p.CallTool(ctx, req)
	if err != nil {
		return nil, err
	}
	result, ok := res.(*mcp.CallToolResult)
	if !ok {
		t.Fatalf("got a %T", res)
	}
	return result, nil
}

func TestAProxySealsTheBackendsStateForTheCallerItAsked(t *testing.T) {
	t.Parallel()
	alice := person("app", "https://a.example", "alice")
	cases := map[string]struct {
		retriedBy *VerifiedToken
		want      string
	}{
		"the same caller": {person("app", "https://a.example", "alice"), "backend-state"},
		"another caller":  {person("app", "https://a.example", "bob"), "Invalid or expired requestState"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, p := askingProxy()
			asked, err := callAs(t, s, p, alice, "")
			if err != nil {
				t.Fatal(err)
			}
			res, err := callAs(t, s, p, tc.retriedBy, asked.RequestState)
			got := ""
			if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok {
				got = rpcErr.Message
			} else if err == nil {
				text, _ := res.Content[0].(*mcp.TextContent)
				got = text.Text
			}
			if asked.RequestState == "backend-state" || got != tc.want {
				t.Fatalf("sent %q, got %q, %v", asked.RequestState, got, err)
			}
		})
	}
}

func TestAProxyRefusesAStateItDidNotSeal(t *testing.T) {
	t.Parallel()
	s, p := askingProxy()
	_, err := callAs(t, s, p, nil, "backend-state")
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("got %v", err)
	}
}

// The front seals the backend's state for the name the client called, so
// a state that one namespaced proxy returned does not reach the backend
// of another proxy whose tool has the same name inside it.
func TestAProxyStateWorksOnlyForTheNameTheClientCalled(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		retry string
		want  string
	}{
		"the same tool":        {"a_ask", "backend-state"},
		"another proxy's tool": {"b_ask", "Invalid or expired requestState"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front, a := askingProxy()
			_, b := askingProxy()
			front.AddProvider(a, WithNamespace("a"))
			front.AddProvider(b, WithNamespace("b"))
			// The client answers the input requests itself, below.
			cs := connectInternal(t, front, &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}})
			asked, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "a_ask", Arguments: map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
				Name:           tc.retry,
				Arguments:      map[string]any{},
				RequestState:   asked.RequestState,
				InputResponses: mcp.InputResponseMap{"ok": &mcp.ElicitResult{Action: "accept"}},
			})
			got := ""
			if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok {
				got = rpcErr.Message
			} else if err == nil {
				text, _ := res.Content[0].(*mcp.TextContent)
				got = text.Text
			}
			if got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}
