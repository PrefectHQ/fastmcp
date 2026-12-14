package fastmcp

import (
	"context"
	"fmt"
	"reflect"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/strargs"
)

// AddPrompt registers a prompt named name. Its arguments are the fields of
// Args, named by their json tags, with the `jsonschema:"..."` tag as the
// description. A field is required unless its json tag has omitempty or
// omitzero, or it has a `default:"..."` tag. Clients send every argument as
// a string: a string field takes it as it is, and any other field decodes
// it as JSON, so "3" is the number 3.
//
// A prompt registered under a name that is already registered replaces the
// earlier one, and the server logs a warning, unless [WithOnDuplicate] says
// otherwise.
//
// Out decides the messages the client gets. A string is one user message.
// A []*mcp.PromptMessage is sent as the messages. An [*mcp.GetPromptResult]
// is sent as it is, and must not set RequestState; use SetState to keep
// values across rounds.
//
// A handler error is a JSON-RPC error, whose message [WithMaskErrorDetails]
// hides unless the error wraps an [*Error]. A panic in fn is such an error
// too, and the server logs it with its stack.
//
// AddPrompt panics when Args is not a struct, a default tag does not decode,
// or Out is any other type.
func AddPrompt[Args, Out any](s *Server, name string,
	fn func(context.Context, Args) (Out, error), opts ...PromptOption,
) {
	cfg := newPromptConfig(opts)
	fields, err := strargs.Fields[Args]()
	if err != nil {
		panic(fmt.Sprintf("fastmcp: prompt %q: %v", name, err))
	}
	convert := messagesFor[Out](name, cfg.description)
	arguments := make([]*mcp.PromptArgument, len(fields))
	for i, f := range fields {
		arguments[i] = &mcp.PromptArgument{Name: f.Name, Description: f.Description, Required: f.Required}
	}
	valid := make([]string, len(fields))
	for i, f := range fields {
		valid[i] = f.Name
	}
	// Held until the component is registered, so that two adds of one key
	// cannot both pass admit.
	prompt := &mcp.Prompt{
		Name:        name,
		Title:       cfg.title,
		Description: cfg.description,
		Arguments:   arguments,
		Meta:        cfg.wireMeta(),
		Icons:       cfg.icons,
	}
	get := func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		args, err := strargs.Decode[Args](req.Params.Arguments)
		if err != nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
		}
		b := binding{Method: "prompts/get", Name: name, Args: req.Params.Arguments}
		ctx, r, err := begin(ctx, s, req, b, req.Params.InputResponses, req.Params.RequestState)
		if err != nil {
			return nil, err
		}
		res, err := protect(r, func() (*mcp.GetPromptResult, error) {
			out, fnErr := fn(ctx, args)
			if fnErr != nil {
				return nil, fnErr
			}
			return convert(out)
		})
		requests, state, err := r.finish(err)
		if err != nil {
			return nil, err
		}
		if state != "" {
			return &mcp.GetPromptResult{InputRequests: requests, RequestState: state}, nil
		}
		return res, nil
	}
	s.adding.Lock()
	defer s.adding.Unlock()
	if v := ComponentVersion(prompt.Meta); v != "" {
		if s.versioned.add("prompt", name, &versionEntry{version: v, def: prompt, checks: cfg.auth, get: requireArguments(prompt, get), completers: cfg.completers}) {
			s.addCompleters("prompt", name, cfg.completers, valid)
			s.changed("prompt")
		}
		return
	}
	if !s.admit("prompt", name) {
		return
	}
	s.addCompleters("prompt", name, cfg.completers, valid)
	s.register("prompt", name)
	// Deferred, so subscribers hear of the change once the SDK has it.
	defer s.changed("prompt")
	defer s.authorizeComponent("prompt", name, cfg.auth, prompt)()
	s.mcp.AddPrompt(prompt, get)
}

// messagesFor picks the conversion for Out once, at registration. The
// prompt's description goes into each result, as Python FastMCP sends it.
func messagesFor[Out any](name, description string) func(Out) (*mcp.GetPromptResult, error) {
	var zero Out
	switch any(zero).(type) {
	case string:
		return func(v Out) (*mcp.GetPromptResult, error) {
			text, _ := any(v).(string)
			return &mcp.GetPromptResult{
				Description: description,
				Messages:    []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}},
			}, nil
		}
	case []*mcp.PromptMessage:
		return func(v Out) (*mcp.GetPromptResult, error) {
			messages, _ := any(v).([]*mcp.PromptMessage)
			return &mcp.GetPromptResult{Description: description, Messages: messages}, nil
		}
	case *mcp.GetPromptResult:
		return func(v Out) (*mcp.GetPromptResult, error) {
			res, _ := any(v).(*mcp.GetPromptResult)
			if res != nil && res.RequestState != "" {
				return nil, errRawRequestState
			}
			return res, nil
		}
	}
	panic(fmt.Sprintf("fastmcp: prompt %q returns %v; return a string, []*mcp.PromptMessage, or *mcp.GetPromptResult", name, reflect.TypeFor[Out]()))
}
