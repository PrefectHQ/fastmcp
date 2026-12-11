package fastmcp

import (
	"context"
	"errors"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A Transform changes the components a server or a provider serves on
// their way to the client: it can rename them, change their schemas, hide
// them, or add components of its own. It is Python FastMCP's Transform.
// The transform package holds the transforms Python FastMCP ships.
//
// Add one to a server with [Server.AddTransform], where it sees every
// component the server serves, its own and its providers', or to one
// provider with [WithTransforms]. Transforms stack in the order they are
// added: the first is closest to the components, and each later one sees
// what the earlier ones made of them.
//
// The list methods get the whole list from the layer below and return the
// list to show. They must not change the components they get, which the
// server shares between requests; return changed copies instead. The other
// methods answer for one component, middleware style: they get the name or
// URI the client asked for, and next, which asks the layer below. A
// transform that renames a component maps the name back before it calls
// next, and answers false for the old name, so that what a list shows is
// what a call reaches.
//
// A Transform runs after the server's middleware, as part of its routing,
// so middleware sees the transformed lists and the names the client sends.
// A server's own auth checks apply to its tools both before transforms see
// them and after, to the tool as the transforms changed it, as Python
// FastMCP checks both: a transform that tags a tool with a restricted tag
// hides it. To keep the checks, change the [Tool] that next returns rather
// than building a new one. An error that a transform's tool returns, and not the layer
// below it, is a tool error, which [WithMaskErrorDetails] masks as it
// masks a handler's error; return [Errorf] for a message the model should
// always see.
//
// Embed [BaseTransform] in a transform's type, to pass through what the
// transform does not change. Later versions may add methods to
// Transform, with defaults on BaseTransform, so a type that embeds it
// keeps compiling.
type Transform interface {
	// ListTools returns the tools to list in place of tools.
	ListTools(ctx context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error)
	// GetTool returns the tool that a tools/call for name reaches, and
	// false when there is none. next asks the layer below.
	GetTool(ctx context.Context, name string, next GetToolFunc) (Tool, bool)
	// ListResources returns the fixed resources to list in place of
	// resources.
	ListResources(ctx context.Context, resources []*mcp.Resource) ([]*mcp.Resource, error)
	// ListResourceTemplates returns the templates to list in place of
	// templates.
	ListResourceTemplates(ctx context.Context, templates []*mcp.ResourceTemplate) ([]*mcp.ResourceTemplate, error)
	// ReadResource reads the resource at the URI req names, and reports
	// false when nothing is served there. next reads from the layer
	// below.
	ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next ReadResourceFunc) (*mcp.ReadResourceResult, bool, error)
	// ListPrompts returns the prompts to list in place of prompts.
	ListPrompts(ctx context.Context, prompts []*mcp.Prompt) ([]*mcp.Prompt, error)
	// GetPrompt renders the prompt req names, and reports false when
	// there is none. next renders it from the layer below.
	GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next GetPromptFunc) (*mcp.GetPromptResult, bool, error)
}

// A Tool is a tool as a [Transform] finds it: its definition, as tools/list
// shows it, and the handler that answers a tools/call for it. Python
// FastMCP's Tool object. [NewTool] builds one from a function.
type Tool struct {
	// Definition is the tool as a list shows it. It is nil when the layers
	// below list no tool by the name a transform asked for: a provider
	// may still serve calls to a name it does not list.
	Definition *mcp.Tool
	// Call answers a tools/call for the tool. The request it gets names
	// the tool by the name it was found by, so a transform that renames
	// a tool passes the client's request on as it is. It is nil in a tool found for
	// a lookup, such as the server's check of a call's arguments, which
	// calls nothing.
	Call ToolCallHandler
	// checks are the server's own auth checks of the tool, which apply
	// to the tool as the transforms leave it too.
	checks []AuthCheck
}

// denied reports whether the tool's auth checks deny the request in ctx
// the tool as its definition shows it.
func (t Tool) denied(ctx context.Context) bool {
	return len(t.checks) > 0 && t.Definition != nil && componentAuth{t.checks, t.Definition}.denies(ctx)
}

// A GetToolFunc finds a tool by name in the layers below a [Transform],
// and reports false when they serve none.
type GetToolFunc func(ctx context.Context, name string) (Tool, bool)

// A ReadResourceFunc reads a resource from the layers below a
// [Transform], and reports false when they serve nothing at the URI.
type ReadResourceFunc func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error)

// A GetPromptFunc renders a prompt from the layers below a [Transform],
// and reports false when they serve no prompt by that name.
type GetPromptFunc func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error)

// BaseTransform implements every method of [Transform] by passing the
// lists and the requests through unchanged. Embed it in a transform's
// type.
type BaseTransform struct{}

// ListTools returns tools.
func (BaseTransform) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	return tools, nil
}

// GetTool returns what next returns.
func (BaseTransform) GetTool(ctx context.Context, name string, next GetToolFunc) (Tool, bool) {
	return next(ctx, name)
}

// ListResources returns resources.
func (BaseTransform) ListResources(_ context.Context, resources []*mcp.Resource) ([]*mcp.Resource, error) {
	return resources, nil
}

// ListResourceTemplates returns templates.
func (BaseTransform) ListResourceTemplates(_ context.Context, templates []*mcp.ResourceTemplate) ([]*mcp.ResourceTemplate, error) {
	return templates, nil
}

// ReadResource returns what next returns.
func (BaseTransform) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest, next ReadResourceFunc) (*mcp.ReadResourceResult, bool, error) {
	return next(ctx, req)
}

// ListPrompts returns prompts.
func (BaseTransform) ListPrompts(_ context.Context, prompts []*mcp.Prompt) ([]*mcp.Prompt, error) {
	return prompts, nil
}

// GetPrompt returns what next returns.
func (BaseTransform) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next GetPromptFunc) (*mcp.GetPromptResult, bool, error) {
	return next(ctx, req)
}

// AddTransform adds t to the transforms that apply to every component s
// serves, after those added before it, as Python FastMCP's add_transform
// does. A transform can be added at any time, including while the server
// is serving; the next request sees it, and clients listening for list
// changes hear of it. AddTransform panics when t is nil.
func (s *Server) AddTransform(t Transform) {
	if t == nil {
		panic("fastmcp: AddTransform: the transform is nil")
	}
	s.mu.Lock()
	s.transforms = append(s.transforms, t)
	s.mu.Unlock()
	s.changes.publish(everythingChanged)
}

// currentTransforms returns a copy of the server's transforms, so that a
// request does not hold the lock while a transform runs.
func (s *Server) currentTransforms() []Transform {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.transforms)
}

// WithTransforms serves the provider's components through ts, the first
// closest to the provider, before any [WithToolNames] or [WithNamespace]
// applies: a transform sees the names the provider gives. Python FastMCP's
// Provider.add_transform. It panics when a transform is nil.
func WithTransforms(ts ...Transform) ProviderOption {
	if slices.Contains(ts, nil) {
		panic("fastmcp: WithTransforms: a transform is nil")
	}
	return func(c *providerConfig) { c.transforms = append(c.transforms, ts...) }
}

// listThrough returns items as ts list them, each transform getting what
// the one before it returned.
func listThrough[T any](ctx context.Context, ts []Transform, items []T,
	list func(Transform, context.Context, []T) ([]T, error),
) ([]T, error) {
	for _, t := range ts {
		var err error
		if items, err = list(t, ctx, items); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// toolChain returns the lookup that ts make of base, the first transform
// closest to base.
//
// Each transform's tool is the transform's own work, so an error its Call
// returns is a failure of the call, which the server turns into a tool
// error after its middleware has seen it, unless it came from the layer
// below, which made it what it is already.
func toolChain(ts []Transform, base GetToolFunc) GetToolFunc {
	get := base
	for _, t := range ts {
		below := get
		get = func(ctx context.Context, name string) (Tool, bool) {
			tool, ok := t.GetTool(ctx, name, func(ctx context.Context, name string) (Tool, bool) {
				found, ok := below(ctx, name)
				if found.Call != nil {
					found.Call = passedUp(calledAs(name, found.Call))
				}
				return found, ok
			})
			if !ok {
				return Tool{}, false
			}
			if tool.Call != nil {
				tool.Call = ownedBy(tool.Call)
			}
			return tool, true
		}
	}
	return get
}

// belowError marks an error that a transform's tool got from the layer
// below it. It adds nothing to the error it wraps, so errors.As and
// errors.Is see through it.
type belowError struct{ err error }

func (e *belowError) Error() string { return e.err.Error() }

func (e *belowError) Unwrap() error { return e.err }

// calledAs returns call with the request it gets named name, the name
// the layer below found the tool by, whatever name the layer above was
// asked for.
func calledAs(name string, call ToolCallHandler) ToolCallHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		if req.Params.Name != name {
			params := *req.Params
			params.Name = name
			renamed := *req
			renamed.Params = &params
			req = &renamed
		}
		return call(ctx, req)
	}
}

// passedUp returns call with its errors marked as coming from below.
func passedUp(call ToolCallHandler) ToolCallHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		res, err := call(ctx, req)
		if err != nil {
			return res, &belowError{err}
		}
		return res, nil
	}
}

// ownedBy returns call with each error that call made itself turned into
// a failure of the call: an error from below passes on as it came, and a
// *jsonrpc.Error of call's own, or a failure, is already what the client
// should get.
func ownedBy(call ToolCallHandler) ToolCallHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		res, err := call(ctx, req)
		if err == nil {
			return res, nil
		}
		if below, ok := err.(*belowError); ok { //nolint:errorlint // only the unwrapped mark is an error passed on unchanged
			return res, below.err
		}
		_, fromBelow := errors.AsType[*belowError](err)
		_, failed := errors.AsType[*failure](err)
		_, isRPC := err.(*jsonrpc.Error) //nolint:errorlint // only an unwrapped one is the transform's own; see finish
		if fromBelow || failed || isRPC {
			return res, err
		}
		return res, &failure{call: binding{Method: "tools/call", Name: clientToolName(ctx, req.Params.Name)}, err: err}
	}
}

// clientToolName returns the name of the tool the client called, in the
// request of the chain ctx is in, so that a masked error names the tool
// the client knows, or else name.
func clientToolName(ctx context.Context, name string) string {
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		if call, ok := state.req.(*mcp.CallToolRequest); ok {
			return call.Params.Name
		}
	}
	return name
}

// readChain returns the read that ts make of base, the first transform
// closest to base.
func readChain(ts []Transform, base ReadResourceFunc) ReadResourceFunc {
	read := base
	for _, t := range ts {
		below := read
		read = func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
			return t.ReadResource(ctx, req, below)
		}
	}
	return read
}

// promptChain returns the render that ts make of base, the first
// transform closest to base.
func promptChain(ts []Transform, base GetPromptFunc) GetPromptFunc {
	get := base
	for _, t := range ts {
		below := get
		get = func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
			return t.GetPrompt(ctx, req, below)
		}
	}
	return get
}
