package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// NeedInput returns an error that ends this round of a tool call, resource
// read, or prompt get by asking the client for input. The client answers
// each request and calls again with the answers; the handler then runs from
// the top. Values stored with SetState come back in that next round.
//
// The call fails with a JSON-RPC error when requests is empty, and with the
// protocol's missing-capability error (-32021) when a request needs a
// client capability, such as elicitation or sampling, that the client did
// not declare. [ClientCapabilities] tells a handler what the client
// declared.
//
// Most handlers ask with Elicit instead, which builds the request from a
// struct type and returns the answer on the next round.
func NeedInput(requests mcp.InputRequestMap) error {
	return &needInputError{requests: requests}
}

type needInputError struct {
	requests mcp.InputRequestMap
}

func (e *needInputError) Error() string {
	return fmt.Sprintf("fastmcp: the handler needs %d inputs from the client", len(e.requests))
}

// binding names the call that a sealed requestState belongs to.
type binding struct {
	Method string // "tools/call", "resources/read", "prompts/get"
	Name   string // tool name, resource URI, or prompt name
	Args   any    // decoded arguments; hashed as canonical JSON, so it must marshal
}

// request is the per-request value that the context functions read.
type request struct {
	server *Server
	req    mcp.Request
	call   binding
	// caps are the capabilities the client declared with this request,
	// nil when it declared none.
	caps *mcp.ClientCapabilities

	// responses are this round's answers; earlier are the answers from
	// the rounds before it, carried in the sealed state.
	responses mcp.InputResponseMap
	earlier   mcp.InputResponseMap

	mu     sync.Mutex
	values map[string]json.RawMessage
}

type requestKey struct{}

// begin installs a request value in ctx. When state is not empty it unseals
// it against b and returns a *jsonrpc.Error with code -32602 on any failure.
func begin[P mcp.Params](ctx context.Context, s *Server, req *mcp.ServerRequest[P], b binding,
	responses mcp.InputResponseMap, state string,
) (context.Context, *request, error) {
	r := &request{server: s, req: req, call: b, caps: req.ClientCapabilities(), responses: responses}
	if state != "" {
		env, err := s.unseal(state, b)
		if err != nil {
			return ctx, nil, err
		}
		r.earlier, r.values = env.Answers, env.Values
	}
	return context.WithValue(ctx, requestKey{}, r), r, nil
}

// finish interprets a handler's error.
//   - nil: returns nil, "", nil.
//   - a NeedInput error: returns its requests and a sealed state that holds
//     the earlier answers, this round's responses, and the SetState values.
//     It returns a *jsonrpc.Error instead when there are no requests, or
//     when one needs a capability the client did not declare.
//   - a *jsonrpc.Error, returned as it is: returns it unchanged, because
//     the handler built it for the client.
//   - an error that wraps a missing-capability *jsonrpc.Error: returns that
//     error, because the protocol requires its code on the wire.
//   - anything else: returns r.visible(err). An error that wraps any other
//     *jsonrpc.Error, such as one an upstream MCP server sent, is masked
//     like any other error.
//
// A caller sends a *jsonrpc.Error that finish returns as a protocol error,
// and any other error as the component's own kind of failure.
func (r *request) finish(err error) (mcp.InputRequestMap, string, error) {
	if err == nil {
		return nil, "", nil
	}
	if need, ok := errors.AsType[*needInputError](err); ok {
		return r.askFor(need.requests)
	}
	if rpcErr, ok := err.(*jsonrpc.Error); ok { //nolint:errorlint // only an unwrapped one is the author's own; see above
		return nil, "", rpcErr
	}
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok && rpcErr.Code == mcp.CodeMissingRequiredClientCapabilities {
		return nil, "", rpcErr
	}
	return nil, "", r.visible(err)
}

// askFor returns requests and a sealed state that holds the earlier
// answers, this round's responses, and the SetState values.
func (r *request) askFor(requests mcp.InputRequestMap) (mcp.InputRequestMap, string, error) {
	// An empty map would make the client retry the call with no answers
	// until it gives up, and a resource or prompt would have nothing to
	// send but the value returned next to the error.
	if len(requests) == 0 {
		return nil, "", &jsonrpc.Error{
			Code:    jsonrpc.CodeInternalError,
			Message: "fastmcp: NeedInput was called with no input requests",
		}
	}
	if err := r.checkCapabilities(requests); err != nil {
		return nil, "", err
	}
	answers := maps.Clone(r.earlier)
	if answers == nil {
		answers = mcp.InputResponseMap{}
	}
	maps.Copy(answers, r.responses)
	r.mu.Lock()
	values := maps.Clone(r.values)
	r.mu.Unlock()
	return requests, r.server.seal(r.call, answers, values), nil
}

// checkCapabilities returns a missing-capability *jsonrpc.Error when a
// request needs a client capability the client did not declare, because
// the protocol forbids sending a client a request it cannot answer.
func (r *request) checkCapabilities(requests mcp.InputRequestMap) error {
	caps := r.capabilities()
	// Sorted, so that the error names the same capability every time.
	for _, id := range slices.Sorted(maps.Keys(requests)) {
		if name, declared := requiredCapability(caps, requests[id]); !declared {
			return missingCapability(name)
		}
	}
	return nil
}

// requiredCapability returns the client capability an input request
// needs, and whether caps declares it.
func requiredCapability(caps *mcp.ClientCapabilities, req mcp.InputRequest) (string, bool) {
	// Sampling and roots are deprecated in 2026-07-28, but a client that
	// declares them still answers them.
	switch req.(type) {
	case *mcp.CreateMessageParams, *mcp.CreateMessageWithToolsParams: //nolint:staticcheck // SA1019: see above
		return "sampling", caps.Sampling != nil //nolint:staticcheck // SA1019: see above
	case *mcp.ListRootsParams: //nolint:staticcheck // SA1019: see above
		return "roots", caps.RootsV2 != nil //nolint:staticcheck // SA1019: see above
	}
	// mcp.InputRequest has an unexported method, so *mcp.ElicitParams is the
	// only other type it can hold.
	return "elicitation", caps.Elicitation != nil
}

// missingCapability returns the protocol's missing-capability error for the
// named client capability.
func missingCapability(name string) *jsonrpc.Error {
	data := map[string]any{"requiredCapabilities": map[string]any{name: map[string]any{}}}
	return &jsonrpc.Error{
		Code:    mcp.CodeMissingRequiredClientCapabilities,
		Message: fmt.Sprintf("fastmcp: the request needs the client's %s capability, which the client did not declare", name),
		Data:    must.Value(json.Marshal(data)),
	}
}

// capabilities returns the capabilities the client declared with this
// request, or an empty value when it declared none.
func (r *request) capabilities() *mcp.ClientCapabilities {
	if r.caps == nil {
		return &mcp.ClientCapabilities{}
	}
	return r.caps
}

// protect calls fn and returns a panic in it as an error, which the caller
// passes to finish like any handler error, so masking applies. The SDK
// calls handlers on its own goroutines, which do not recover, so without
// this one panicking handler would end the process and every session in it.
// The server logs the panic value and the stack.
func protect[T any](r *request, fn func() (T, error)) (v T, err error) {
	defer func() {
		if p := recover(); p != nil {
			r.server.logger().Error("fastmcp: a handler panicked",
				"method", r.call.Method, "name", r.call.Name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			err = fmt.Errorf("fastmcp: the handler panicked: %v", p)
		}
	}()
	return fn()
}

func requestFrom(ctx context.Context) (*request, bool) {
	r, ok := ctx.Value(requestKey{}).(*request)
	return r, ok
}

// answer returns the client's answer to the elicitation with the given id,
// from this round or an earlier one.
func (r *request) answer(id string) (*mcp.ElicitResult, bool) {
	resp, ok := r.responses[id]
	if !ok {
		resp = r.earlier[id]
	}
	result, ok := resp.(*mcp.ElicitResult)
	return result, ok
}

func (r *request) putState(key string, raw json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values == nil {
		r.values = map[string]json.RawMessage{}
	}
	r.values[key] = raw
}

func (r *request) getState(key string) (json.RawMessage, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, ok := r.values[key]
	return raw, ok
}

// session returns nil when the request did not come from a server session,
// as in a test that builds a request value by hand.
func (r *request) session() *mcp.ServerSession {
	ss, _ := r.req.GetSession().(*mcp.ServerSession)
	return ss
}

// id returns the JSON-RPC request id as a string, or "" when the request
// has none.
func (r *request) id() string {
	raw := r.req.GetID().Raw()
	if raw == nil {
		return ""
	}
	return fmt.Sprint(raw)
}

func (r *request) progressToken() any {
	return r.req.GetParams().GetMeta()["progressToken"]
}

// header returns the HTTP request's header, or nil on stdio and in memory.
func (r *request) header() http.Header {
	extra := r.req.GetExtra()
	if extra == nil {
		return nil
	}
	return extra.Header
}
