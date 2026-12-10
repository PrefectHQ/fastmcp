package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NeedInput returns an error that ends this round of a tool call, resource
// read, or prompt get by asking the client for input. The client answers
// each request and calls again with the answers; the handler then runs from
// the top. Values stored with SetState come back in that next round.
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
func (s *Server) begin(ctx context.Context, req mcp.Request, b binding,
	responses mcp.InputResponseMap, state string,
) (context.Context, *request, error) {
	r := &request{server: s, req: req, call: b, responses: responses}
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
//   - a *jsonrpc.Error: returns it unchanged.
//   - anything else: returns s.visible(err).
func (r *request) finish(err error) (mcp.InputRequestMap, string, error) {
	if err == nil {
		return nil, "", nil
	}
	if need, ok := errors.AsType[*needInputError](err); ok {
		answers := maps.Clone(r.earlier)
		if answers == nil {
			answers = mcp.InputResponseMap{}
		}
		maps.Copy(answers, r.responses)
		r.mu.Lock()
		values := maps.Clone(r.values)
		r.mu.Unlock()
		return need.requests, r.server.seal(r.call, answers, values), nil
	}
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return nil, "", rpcErr
	}
	return nil, "", r.server.visible(err)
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
