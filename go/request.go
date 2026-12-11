package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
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
	// Principal is the caller's principal (see principalOf), or "" for a
	// request without a token.
	Principal string
}

// request is the per-request value that the context functions read.
type request struct {
	// server is nil only in the request Detach installs, which serves the
	// context functions and nothing that needs the server.
	server *Server
	// src is where the request's details come from and where its log
	// records and progress go: the live request, or a snapshot.
	src  requestSource
	call binding

	// responses are this round's answers; earlier are the answers from
	// the rounds before it, carried in the sealed state.
	responses mcp.InputResponseMap
	earlier   mcp.InputResponseMap

	mu     sync.Mutex
	values map[string]json.RawMessage

	// rules are the caller's visibility rules this request read, shared
	// with the requests begun inside it, or nil for a request that did
	// not arrive from a client, such as a detached one, which reads them
	// each time.
	rules *callerRulesCache
}

type requestKey struct{}

// begin installs a request value in ctx. When state is not empty it unseals
// it against b and returns a *jsonrpc.Error with code -32602 on any failure.
func begin[P mcp.Params](ctx context.Context, s *Server, req *mcp.ServerRequest[P], b binding,
	responses mcp.InputResponseMap, state string,
) (context.Context, *request, error) {
	b = boundToCaller(ctx, b)
	r := &request{server: s, src: sourceOf(ctx, b.Method, req), call: b, responses: responses}
	if outer, ok := requestFrom(ctx); ok {
		r.rules = outer.rules
	}
	if state != "" {
		env, err := s.unseal(state, b)
		if err != nil {
			return ctx, nil, err
		}
		r.earlier, r.values = env.Answers, env.Values
	}
	return withRequest(ctx, r), r, nil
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
//   - anything else: returns err in a *failure, which the dispatcher turns
//     into what the client sees after the middleware has seen it. An error
//     that wraps any other *jsonrpc.Error, such as one an upstream MCP
//     server sent, is masked like any other error.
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
	return nil, "", &failure{call: r.call, err: err}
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
	// A nil request would crash the capability check below, outside the
	// recovery that protect gives the handler.
	for _, id := range slices.Sorted(maps.Keys(requests)) {
		if isNilRequest(requests[id]) {
			return nil, "", &jsonrpc.Error{
				Code:    jsonrpc.CodeInternalError,
				Message: fmt.Sprintf("fastmcp: input request %q is nil", id),
			}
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
	if d, ok := r.src.(detachedSource); ok && d.sink.StateTTL > 0 {
		return requests, r.server.sealFor(r.call, answers, values, d.sink.StateTTL), nil
	}
	return requests, r.server.seal(r.call, answers, values), nil
}

// isNilRequest reports whether req is nil or a nil pointer inside the
// interface. Every mcp.InputRequest is a pointer type.
func isNilRequest(req mcp.InputRequest) bool {
	return req == nil || reflect.ValueOf(req).IsNil()
}

// checkCapabilities returns a missing-capability *jsonrpc.Error when a
// request needs a client capability the client did not declare, because
// the protocol forbids sending a client a request it cannot answer.
func (r *request) checkCapabilities(requests mcp.InputRequestMap) error {
	caps := r.capabilities()
	// Sorted, so that the error names the same capability every time.
	for _, id := range slices.Sorted(maps.Keys(requests)) {
		if required, declared := requiredCapability(caps, requests[id]); !declared {
			return missingCapability(required)
		}
	}
	return nil
}

// capability is a client capability an input request needs. Its wire form
// is the requiredCapabilities value that names it, such as
// {"elicitation": {"url": {}}}.
type capability struct {
	// name is the top-level capability, such as "elicitation".
	name string
	// mode is the elicitation mode, "form" or "url", or empty for any
	// other capability and for an elicitation with no mode to name.
	mode string
}

func (c capability) String() string {
	if c.mode == "" {
		return c.name
	}
	return c.name + " " + c.mode
}

// requiredCapability returns the client capability an input request
// needs, and whether caps declares it.
func requiredCapability(caps *mcp.ClientCapabilities, req mcp.InputRequest) (capability, bool) {
	// Sampling and roots are deprecated in 2026-07-28, but a client that
	// declares them still answers them.
	switch req.(type) {
	case *mcp.CreateMessageParams, *mcp.CreateMessageWithToolsParams: //nolint:staticcheck // SA1019: see above
		return capability{name: "sampling"}, caps.Sampling != nil //nolint:staticcheck // SA1019: see above
	case *mcp.ListRootsParams: //nolint:staticcheck // SA1019: see above
		return capability{name: "roots"}, caps.RootsV2 != nil //nolint:staticcheck // SA1019: see above
	}
	// mcp.InputRequest has an unexported method, so *mcp.ElicitParams is the
	// only other type it can hold.
	p, _ := req.(*mcp.ElicitParams)
	return elicitationCapability(caps.Elicitation, p)
}

// elicitationCapability returns the elicitation mode p needs, and whether
// declared offers it. The spec treats an empty elicitation object as form
// mode only, and forbids sending a mode the client did not declare.
func elicitationCapability(declared *mcp.ElicitationCapabilities, p *mcp.ElicitParams) (capability, bool) {
	urlMode := p.Mode == "url" || p.Mode == "" && p.URL != ""
	switch {
	case urlMode:
		return capability{name: "elicitation", mode: "url"}, declared != nil && declared.URL != nil
	case declared == nil:
		return capability{name: "elicitation"}, false
	}
	return capability{name: "elicitation", mode: "form"}, declared.Form != nil || declared.URL == nil
}

// missingCapability returns the protocol's missing-capability error for the
// capability required.
func missingCapability(required capability) *jsonrpc.Error {
	var want any = map[string]any{}
	if required.mode != "" {
		want = map[string]any{required.mode: map[string]any{}}
	}
	data := map[string]any{"requiredCapabilities": map[string]any{required.name: want}}
	return &jsonrpc.Error{
		Code:    mcp.CodeMissingRequiredClientCapabilities,
		Message: fmt.Sprintf("fastmcp: the request needs the client's %s capability, which the client did not declare", required),
		Data:    must.Value(json.Marshal(data)),
	}
}

// capabilities returns the capabilities the client declared with this
// request, or an empty value when it declared none.
func (r *request) capabilities() *mcp.ClientCapabilities {
	if caps := r.src.clientCapabilities(); caps != nil {
		return caps
	}
	return &mcp.ClientCapabilities{}
}

// protect calls fn and returns a panic in it as an error, which the caller
// passes to finish like any handler error, so masking applies. The SDK
// calls handlers on its own goroutines, which do not recover, so without
// this one panicking handler would end the process and every session in it.
// The server logs the panic value and the stack.
func protect[T any](r *request, fn func() (T, error)) (v T, err error) {
	defer func() {
		if p := recover(); p != nil {
			logger, call := slog.Default(), binding{}
			if r != nil {
				call = r.call
				if r.server != nil {
					logger = r.server.logger()
				}
			}
			logger.Error("fastmcp: a handler panicked",
				"method", call.Method, "name", call.Name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			err = fmt.Errorf("fastmcp: the handler panicked: %v", p)
		}
	}()
	return fn()
}

func requestFrom(ctx context.Context) (*request, bool) {
	r, ok := ctx.Value(requestKey{}).(*request)
	return r, ok
}

func withRequest(ctx context.Context, r *request) context.Context {
	return context.WithValue(ctx, requestKey{}, r)
}

// response returns the client's answer to the input request with the given
// id, from this round or an earlier one.
func (r *request) response(id string) (mcp.InputResponse, bool) {
	if resp, ok := r.responses[id]; ok {
		return resp, true
	}
	resp, ok := r.earlier[id]
	return resp, ok
}

// answer returns the client's answer to the elicitation with the given id.
func (r *request) answer(id string) (*mcp.ElicitResult, bool) {
	resp, _ := r.response(id)
	result, ok := resp.(*mcp.ElicitResult)
	return result, ok
}

// InputResponse returns the client's answer to the input request with the
// given id, if the client has answered it, from this round or an earlier
// one. R is the type of the answer: [*mcp.CreateMessageResult] for a
// sampling request, [*mcp.CreateMessageWithToolsResult] for a sampling
// request with tools, [*mcp.ListRootsResult] for a roots request, and
// [*mcp.ElicitResult] for an elicitation. It reports false when there is no
// answer to that id, or the answer is another type.
//
// Use it to read the answers to requests that [NeedInput] sent, which
// [Elicit] reads for itself.
func InputResponse[R mcp.InputResponse](ctx context.Context, id string) (R, bool) {
	var zero R
	r, ok := requestFrom(ctx)
	if !ok {
		return zero, false
	}
	resp, ok := r.response(id)
	if !ok {
		return zero, false
	}
	if direct, isR := resp.(R); isR {
		return direct, true
	}
	converted, ok := otherSamplingResult(resp).(R)
	return converted, ok
}

//nolint:staticcheck // SA1019: sampling is deprecated in 2026-07-28 and still supported.
func isToolUse(c mcp.Content) bool {
	_, ok := c.(*mcp.ToolUseContent)
	return ok
}

// otherSamplingResult returns resp as the other sampling result type, or nil
// when resp is not a sampling result or does not fit. go-sdk decodes every
// sampling answer it receives as a *mcp.CreateMessageWithToolsResult, so a
// handler that asked without tools would never get its own result type
// otherwise. An answer with more than one content block does not fit
// *mcp.CreateMessageResult.
//
//nolint:staticcheck // SA1019: sampling is deprecated in 2026-07-28 and still supported.
func otherSamplingResult(resp mcp.InputResponse) mcp.InputResponse {
	switch got := resp.(type) {
	case *mcp.CreateMessageWithToolsResult:
		// A tool_use block is not content a plain result can hold.
		if len(got.Content) == 1 && !isToolUse(got.Content[0]) {
			return &mcp.CreateMessageResult{Meta: got.Meta, Content: got.Content[0], Model: got.Model, Role: got.Role, StopReason: got.StopReason}
		}
	case *mcp.CreateMessageResult:
		return &mcp.CreateMessageWithToolsResult{Meta: got.Meta, Content: []mcp.Content{got.Content}, Model: got.Model, Role: got.Role, StopReason: got.StopReason}
	}
	return nil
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
