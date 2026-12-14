package fastmcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// transformProvider returns p with its components served through ts, or
// p itself when ts is empty. A [SkillSource] stays one: transforms change
// components, and skills are served apart from them.
func transformProvider(p Provider, ts []Transform) Provider {
	if len(ts) == 0 {
		return p
	}
	t := &transformedProvider{inner: p, transforms: ts}
	if source, ok := p.(SkillSource); ok {
		return withSkills{t, source}
	}
	return t
}

// transformedProvider is a provider whose components pass through
// transforms.
type transformedProvider struct {
	inner      Provider
	transforms []Transform
}

func (p *transformedProvider) servedServers() []*Server { return servedServers(p.inner) }

func (p *transformedProvider) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	tools, err := p.inner.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	return listThrough(ctx, p.transforms, tools, Transform.ListTools)
}

// tools returns the lookup of the provider's tools through its transforms.
// A name the provider does not list still reaches it, since a provider may
// serve a call to a name it does not list.
func (p *transformedProvider) tools() GetToolFunc {
	return toolChain(p.transforms, func(ctx context.Context, name string) (Tool, bool) {
		def, _ := listedTool(ctx, p.inner, name)
		return Tool{Definition: def, Call: func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
			res, served, err := p.inner.CallTool(withoutScope(ctx), req)
			if !served {
				return nil, &notServedError{name: req.Params.Name}
			}
			return res, err
		}}, true
	})
}

// notServedError is the error a transformed provider's tool returns when
// the provider below serves no tool by the name the call reached it with,
// so that the provider reports the call unserved and the server asks the
// next one.
type notServedError struct{ name string }

func (e *notServedError) Error() string { return fmt.Sprintf("unknown tool %q", e.name) }

func (e *notServedError) Unwrap() error { return unknownComponent("tool", e.name) }

func (p *transformedProvider) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	tool, ok := p.tools()(ctx, req.Params.Name)
	if !ok {
		return nil, false, nil
	}
	res, err := tool.Call(context.WithValue(ctx, scopeKey{}, &providerScope{provider: p, req: req}), req)
	if _, unserved := errors.AsType[*notServedError](err); unserved {
		return nil, false, nil
	}
	return res, true, err
}

// scopeKey keys the providerScope of a call that a provider's transform
// serves.
type scopeKey struct{}

// A providerScope is the provider whose transform serves the tool a call
// runs, and the call's request. [ListTools] and [CallTool] in the tool's
// handler reach the provider's tools, by the names its transforms see, as
// those of a server's transform reach the server's: a search transform
// given to a mounted server with [WithTransforms] searches that server.
type providerScope struct {
	provider *transformedProvider
	req      *mcp.CallToolRequest
}

// scopeOf returns the providerScope of the call ctx is in, if any.
func scopeOf(ctx context.Context) (*providerScope, bool) {
	scope, _ := ctx.Value(scopeKey{}).(*providerScope)
	return scope, scope != nil
}

// withoutScope returns ctx outside any providerScope, for the layer below
// a provider's transforms, whose handlers serve their own server.
func withoutScope(ctx context.Context) context.Context {
	if _, ok := scopeOf(ctx); !ok {
		return ctx
	}
	return context.WithValue(ctx, scopeKey{}, (*providerScope)(nil))
}

// listTools lists the provider's tools through its transforms.
func (sc *providerScope) listTools(ctx context.Context) ([]*mcp.Tool, error) {
	return sc.provider.ListTools(nestedContext(ctx))
}

// callTool calls the provider's tool name, through its transforms, with
// the session and headers of the call in scope.
func (sc *providerScope) callTool(ctx context.Context, params *mcp.CallToolParamsRaw) (*mcp.CallToolResult, error) {
	req := *sc.req
	req.Params = params
	res, served, err := sc.provider.CallTool(nestedContext(ctx), &req)
	if !served {
		return nil, fmt.Errorf("%w: %w", ErrNotFound, unknownComponent("tool", params.Name))
	}
	if err != nil {
		return nil, err
	}
	typed, ok := res.(*mcp.CallToolResult)
	if !ok {
		return nil, fmt.Errorf("fastmcp: tools/call returned a %T, not a %T", res, typed)
	}
	return typed, nil
}

// lookupTool finds the tool by name through the transforms, without
// listing the provider's tools as a client's tools/list does.
func (p *transformedProvider) lookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	tool, ok := p.tools()(ctx, name)
	return tool.Definition, ok && tool.Definition != nil
}

func (p *transformedProvider) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	resources, err := p.inner.ListResources(ctx)
	if err != nil {
		return nil, err
	}
	return listThrough(ctx, p.transforms, resources, Transform.ListResources)
}

func (p *transformedProvider) ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	templates, err := p.inner.ListResourceTemplates(ctx)
	if err != nil {
		return nil, err
	}
	return listThrough(ctx, p.transforms, templates, Transform.ListResourceTemplates)
}

func (p *transformedProvider) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return readChain(p.transforms, p.inner.ReadResource)(ctx, req)
}

func (p *transformedProvider) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	prompts, err := p.inner.ListPrompts(ctx)
	if err != nil {
		return nil, err
	}
	return listThrough(ctx, p.transforms, prompts, Transform.ListPrompts)
}

func (p *transformedProvider) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	return promptChain(p.transforms, p.inner.GetPrompt)(ctx, req)
}

func (p *transformedProvider) Start(ctx context.Context) error { return p.inner.Start(ctx) }

func (p *transformedProvider) Stop(ctx context.Context) error { return p.inner.Stop(ctx) }
