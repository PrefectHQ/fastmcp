package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxCompletionValues is the most values one completion response may
// hold, which the protocol caps at 100.
const maxCompletionValues = 100

// A CompletionRequest is a request to complete one argument of a prompt or
// one parameter of a resource template.
type CompletionRequest struct {
	// Ref names what is being completed: a prompt, by Name, or a resource
	// template, by URI as it was registered.
	Ref *mcp.CompleteReference
	// Argument is the name of the argument or parameter, and Value is what
	// the user has typed so far.
	Argument, Value string
	// Arguments holds the values of the other arguments that are already
	// chosen. It is nil when the client sent none.
	Arguments map[string]string
}

// A Completion is a completion response: candidate values for one
// argument. A response holds at most 100 values. When a handler returns
// more, the server keeps the first 100 and sets Total, when the handler
// left it 0, to the number returned, and HasMore. A handler that fetched
// only part of a larger set sets Total and HasMore itself.
type Completion struct {
	Values  []string
	Total   int
	HasMore bool
}

// A CompletionHandler answers every completion request that no [Complete]
// option answers, as Python FastMCP's @mcp.completion handler does. A nil
// result means no candidates.
type CompletionHandler func(ctx context.Context, req *CompletionRequest) (*Completion, error)

// A CompleteFunc returns the candidates for one argument, given what the
// user has typed so far and the other arguments' values that are already
// chosen, which is nil when there are none. It should filter its
// candidates by value so that the list narrows as the user types.
type CompleteFunc func(ctx context.Context, value string, resolved map[string]string) ([]string, error)

// WithCompletion sets the handler for the completion requests that no
// [Complete] option answers, and makes the server advertise the
// completions capability. Python FastMCP's @mcp.completion.
func WithCompletion(h CompletionHandler) ServerOption {
	return func(c *serverConfig) {
		c.setup = append(c.setup, func(s *Server) {
			s.completion = h
			s.caps.Completions = &mcp.CompletionCapabilities{}
		})
	}
}

// A CompleteOption makes a prompt or a resource template complete one of
// its arguments.
type CompleteOption struct {
	arg string
	fn  CompleteFunc
}

// Complete completes the argument or template variable named arg with fn.
// It goes with [AddPrompt], where arg is a field of the argument struct,
// and with [AddResourceTemplate], where arg is a variable of the template.
// A request for an argument with no Complete option goes to the handler
// from [WithCompletion], and with none to an empty list.
//
// Adding a component with Complete makes the server advertise the
// completions capability, which the SDK reads without a lock. So the
// registration panics once the server has started serving, unless the
// capability is already advertised, as it is with [WithCompletion] or an
// earlier Complete. It also panics when arg is not an argument of the
// component, and [AddResource] panics when given Complete, because a fixed
// resource has no parameters.
func Complete(arg string, fn CompleteFunc) CompleteOption {
	return CompleteOption{arg, fn}
}

func (o CompleteOption) applyPrompt(c *promptConfig) {
	if c.completers == nil {
		c.completers = map[string]CompleteFunc{}
	}
	c.completers[o.arg] = o.fn
}

func (o CompleteOption) applyResource(c *resourceConfig) {
	if c.completers == nil {
		c.completers = map[string]CompleteFunc{}
	}
	c.completers[o.arg] = o.fn
}

// completerKey names one argument of a prompt, by name, or of a resource
// template, by the template as registered.
type completerKey struct{ kind, name, arg string }

// addCompleters records the completers a component was registered with.
// valid lists the argument names the component has.
func (s *Server) addCompleters(kind, name string, completers map[string]CompleteFunc, valid []string) {
	for arg := range completers {
		if !slices.Contains(valid, arg) {
			panic(fmt.Sprintf("fastmcp: %s %q has no argument %q to complete", kind, name, arg))
		}
	}
	// A component registered again replaces the earlier one's completers.
	s.forgetCompleters(kind, name)
	if len(completers) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.caps.Completions == nil {
		if s.serving.Load() {
			panic(fmt.Sprintf("fastmcp: %s %q adds completion after the server started serving", kind, name))
		}
		s.caps.Completions = &mcp.CompletionCapabilities{}
	}
	for arg, fn := range completers {
		s.completers[completerKey{kind, name, arg}] = fn
	}
}

// forgetCompleters drops the completers of a removed component.
func (s *Server) forgetCompleters(kind, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.completers {
		if k.kind == kind && k.name == name {
			delete(s.completers, k)
		}
	}
}

// complete answers completion/complete. The SDK's own handler is not
// used, because it must be set when the SDK server is built and a
// component can add a completer later, and because the SDK advertises the
// completions capability whenever it is set. Without the capability the
// request goes to the SDK, which answers method not found.
func (s *Server) complete(ctx context.Context, req *mcp.CompleteRequest, next mcp.MethodHandler) (mcp.Result, error) {
	s.mu.Lock()
	advertised := s.caps.Completions != nil
	s.mu.Unlock()
	if !advertised {
		return next(ctx, "completion/complete", req)
	}
	p := req.Params
	if p == nil || p.Ref == nil || p.Argument.Name == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "completion/complete needs a ref and an argument name"}
	}
	cr := &CompletionRequest{Ref: p.Ref, Argument: p.Argument.Name, Value: p.Argument.Value}
	if p.Context != nil {
		cr.Arguments = p.Context.Arguments
	}
	if err := s.checkReference(ctx, req, next); err != nil {
		return nil, err
	}
	completion, err := s.candidates(ctx, cr)
	if err != nil {
		return nil, s.completionError(err, cr)
	}
	return &mcp.CompleteResult{Completion: capCompletion(completion)}, nil
}

// checkReference refuses a reference that names no prompt or template the
// server serves, with the error the spec asks for, so that a handler cannot
// be used to probe for components that lists do not show. Python FastMCP
// answers such a request with an empty list instead.
//
// The components this package registered are known at once. The rest, from
// providers or added through MCP, are found in the merged list.
func (s *Server) checkReference(ctx context.Context, req *mcp.CompleteRequest, next mcp.MethodHandler) error {
	ref := req.Params.Ref
	kind, name := "prompt", ref.Name
	if ref.Type == "ref/resource" {
		kind, name = "resource template", ref.URI
	}
	if s.hidden(ctx, kind, name) {
		return unknownComponent(kind, name)
	}
	s.mu.Lock()
	known := s.registered[componentKey{kind, name}]
	s.mu.Unlock()
	// A known component may still be disabled, which the merged list
	// below leaves out.
	if known && !s.filtersComponents(ctx) {
		return nil
	}
	if kind == "prompt" {
		res, err := promptLister.list(ctx, s, &mcp.ListPromptsRequest{Session: req.Session, Params: &mcp.ListPromptsParams{}}, next)
		if list, ok := res.(*mcp.ListPromptsResult); err == nil && ok {
			for _, p := range list.Prompts {
				if p.Name == name {
					return nil
				}
			}
		}
	} else {
		res, err := templateLister.list(ctx, s, &mcp.ListResourceTemplatesRequest{Session: req.Session, Params: &mcp.ListResourceTemplatesParams{}}, s.advertiseTemplates(next))
		if list, ok := res.(*mcp.ListResourceTemplatesResult); err == nil && ok {
			for _, t := range list.ResourceTemplates {
				if t.URITemplate == name {
					return nil
				}
			}
		}
	}
	return unknownComponent(kind, name)
}

// candidates asks the argument's completer, or else the server's handler.
func (s *Server) candidates(ctx context.Context, req *CompletionRequest) (*Completion, error) {
	s.mu.Lock()
	var fn CompleteFunc
	switch req.Ref.Type {
	case "ref/prompt":
		fn = s.completers[completerKey{"prompt", req.Ref.Name, req.Argument}]
	case "ref/resource":
		fn = s.completers[completerKey{"resource template", req.Ref.URI, req.Argument}]
	}
	handler := s.completion
	s.mu.Unlock()
	switch {
	case fn != nil:
		return protect(s.requestOf(ctx, req), func() (*Completion, error) {
			values, err := fn(ctx, req.Value, req.Arguments)
			return &Completion{Values: values}, err
		})
	case handler != nil:
		return protect(s.requestOf(ctx, req), func() (*Completion, error) { return handler(ctx, req) })
	}
	return nil, nil
}

// requestOf returns a request for protect to log a panic in a completer
// with, as a panic in a tool is logged: the dispatcher's request names no
// call, so the copy names the completion method and the prompt or
// template the reference points at.
func (s *Server) requestOf(ctx context.Context, req *CompletionRequest) *request {
	r, _ := requestFrom(ctx)
	name := req.Ref.Name
	if req.Ref.Type == "ref/resource" {
		name = req.Ref.URI
	}
	return &request{server: r.server, src: r.src, call: binding{Method: "completion/complete", Name: name}}
}

// completionError hides the details of a failed completion when the
// server masks errors, except for an [*Error].
func (s *Server) completionError(err error, req *CompletionRequest) error {
	if !s.cfg.maskErrors {
		return err
	}
	if shown, ok := errors.AsType[*Error](err); ok {
		return shown
	}
	s.logger().Error("completion error hidden from the client", "argument", req.Argument, "error", err)
	return fmt.Errorf("Error completing argument '%s'", req.Argument)
}

// capCompletion converts a completion to its wire form, cut to the
// protocol's limit.
func capCompletion(c *Completion) mcp.CompletionResultDetails {
	if c == nil {
		return mcp.CompletionResultDetails{Values: []string{}}
	}
	out := mcp.CompletionResultDetails{Values: c.Values, Total: c.Total, HasMore: c.HasMore}
	if out.Values == nil {
		out.Values = []string{}
	}
	if len(out.Values) > maxCompletionValues {
		if out.Total == 0 {
			out.Total = len(out.Values)
		}
		out.Values = out.Values[:maxCompletionValues]
		out.HasMore = true
	}
	return out
}
