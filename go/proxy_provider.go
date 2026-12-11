package fastmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/responsecache"
)

// A ProxyProvider serves the components of a backend MCP server;
// [NewProxyProvider] returns one.
type ProxyProvider struct {
	BaseProvider
	target ProxyTarget
	ttl    time.Duration

	tools     listCache[mcp.Tool]
	resources listCache[mcp.Resource]
	templates listCache[mcp.ResourceTemplate]
	prompts   listCache[mcp.Prompt]

	// skills makes the provider a skill source (WithProxySkills).
	skills     bool
	skillCache listCache[proxiedSkill]
	// skillsRead are the skills the last list of skills read, by URI,
	// which ProxyProvider.mu guards.
	skillsRead map[string]*proxiedSkill

	// mu guards the connection of a shared target and its start.
	mu sync.Mutex
	shared
}

// A list the proxy reads from its backend, and so what it caches, has at
// most maxProxyListItems items on at most maxProxyListPages pages, the
// page limit of Python FastMCP's client, against a backend that pages
// without end.
const (
	maxProxyListItems = 10_000
	maxProxyListPages = 250
)

// A listPage reads the page of a list at cursor, returning its items and
// the next page's cursor.
type listPage[T any] func(ctx context.Context, cs *mcp.ClientSession, cursor string) ([]*T, string, error)

// ListTools returns the backend's tools.
func (p *ProxyProvider) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	return proxyList(ctx, p, &p.tools, "tools/list", func(ctx context.Context, cs *mcp.ClientSession, cursor string) ([]*mcp.Tool, string, error) {
		res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return res.Tools, res.NextCursor, nil
	})
}

// ListResources returns the backend's fixed resources.
func (p *ProxyProvider) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	return proxyList(ctx, p, &p.resources, "resources/list", func(ctx context.Context, cs *mcp.ClientSession, cursor string) ([]*mcp.Resource, string, error) {
		res, err := cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return res.Resources, res.NextCursor, nil
	})
}

// ListResourceTemplates returns the backend's resource templates.
func (p *ProxyProvider) ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	return proxyList(ctx, p, &p.templates, "resources/templates/list", func(ctx context.Context, cs *mcp.ClientSession, cursor string) ([]*mcp.ResourceTemplate, string, error) {
		res, err := cs.ListResourceTemplates(ctx, &mcp.ListResourceTemplatesParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return res.ResourceTemplates, res.NextCursor, nil
	})
}

// ListPrompts returns the backend's prompts.
func (p *ProxyProvider) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	return proxyList(ctx, p, &p.prompts, "prompts/list", func(ctx context.Context, cs *mcp.ClientSession, cursor string) ([]*mcp.Prompt, string, error) {
		res, err := cs.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return res.Prompts, res.NextCursor, nil
	})
}

// proxyList returns one of the backend's lists. A list request asks the
// backend, as does a lookup, such as a call's, when the cache has no list
// younger than the provider's TTL. Each list read from the backend
// replaces the cached one, unless a newer read started first. A backend
// without the method has an empty list.
func proxyList[T any](ctx context.Context, p *ProxyProvider, cache *listCache[T], method string, page listPage[T]) ([]*T, error) {
	// The backend owns its registry and authorization, including permissions
	// from request headers the front server forwards without verifying.
	responsecache.PreventStorage(ctx)
	if methodOf(ctx) != method {
		if items, fresh := cache.get(p.ttl); fresh {
			return items, nil
		}
	}
	generation := cache.begin()
	var items []*T
	err := p.do(ctx, func(b *backendSession, _ *frontCall) error {
		cursor := ""
		for range maxProxyListPages {
			got, next, err := page(ctx, b.cs, cursor)
			if err != nil {
				return err
			}
			items = append(items, got...)
			if len(items) > maxProxyListItems {
				return fmt.Errorf("fastmcp: the proxy's backend lists more than %d items for %s", maxProxyListItems, method)
			}
			if next == "" {
				return nil
			}
			cursor = next
		}
		return fmt.Errorf("fastmcp: the proxy's backend lists more than %d pages for %s", maxProxyListPages, method)
	})
	if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok && rpcErr.Code == jsonrpc.CodeMethodNotFound {
		items, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	cache.put(generation, items)
	return cache.copies(items), nil
}

// methodOf returns the method of the request in ctx, or "".
func methodOf(ctx context.Context) string {
	r, ok := requestFrom(ctx)
	if !ok {
		return ""
	}
	return r.src.method()
}

// CallTool calls the backend's tool, when the backend lists one by the
// name req gives.
func (p *ProxyProvider) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	b := binding{Method: "tools/call", Name: calledName(ctx, req.Params.Name), Args: req.Params.Arguments}
	tools, err := p.ListTools(ctx)
	if err != nil {
		return nil, true, &failure{call: b, err: err}
	}
	if _, found := first(tools, func(t *mcp.Tool) bool { return t.Name == req.Params.Name }); !found {
		return nil, false, nil
	}
	if detached(ctx) {
		// Python FastMCP forbids background tasks on a proxy's tools: the
		// backend runs the tool, and a task would hold a backend
		// connection for as long as it runs.
		return nil, true, &failure{call: b, err: Errorf("Tool %q is served by a proxy, which does not run tools as background tasks.", req.Params.Name)}
	}
	state, err := openState(ctx, b, req.Params.RequestState)
	if err != nil {
		return nil, true, err
	}
	params := &mcp.CallToolParams{
		Name:           req.Params.Name,
		Arguments:      arguments(req.Params.Arguments),
		InputResponses: req.Params.InputResponses,
		RequestState:   state,
	}
	var res *mcp.CallToolResult
	err = p.do(ctx, func(s *backendSession, f *frontCall) error {
		params.Meta = proxyMeta(ctx, f.token)
		res, err = s.cs.CallTool(ctx, params)
		return err
	})
	if err != nil {
		return nil, true, backendError(b, err)
	}
	return &mcp.CallToolResult{
		Meta:              resultMeta(res.Meta),
		Content:           res.Content,
		StructuredContent: res.StructuredContent,
		IsError:           res.IsError,
		InputRequests:     res.InputRequests,
		RequestState:      sealState(ctx, b, res.RequestState),
	}, true, nil
}

// ForbidsTasks reports that none of the backend's tools run as background
// tasks, as Python FastMCP forbids tasks on a proxy's components: the
// backend runs the tool, and a task would hold a backend connection for
// as long as it runs. It makes the provider a tasks.Forbidder, so the
// tasks extension runs a proxied tool's calls at once and does not list
// the tool as a task.
func (p *ProxyProvider) ForbidsTasks(context.Context, string) bool { return true }

// detached reports whether ctx is a request that [Detach] made, such as
// a background task's.
func detached(ctx context.Context) bool {
	r, ok := requestFrom(ctx)
	if !ok {
		return false
	}
	_, isDetached := r.src.(detachedSource)
	return isDetached
}

// arguments returns a call's raw arguments for the backend, or nil when
// the client sent none, which go-sdk sends as an empty object.
func arguments(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

// ReadResource reads from the backend, when it lists a resource at the
// URI req gives or a template that matches it. A template this package
// cannot parse matches every URI, because the backend may serve reads
// through it.
func (p *ProxyProvider) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	uri := req.Params.URI
	b := binding{Method: "resources/read", Name: calledName(ctx, uri)}
	served, err := p.servesURI(ctx, uri)
	if err != nil {
		return nil, true, &failure{call: b, err: err}
	}
	if !served {
		return nil, false, nil
	}
	state, err := openState(ctx, b, req.Params.RequestState)
	if err != nil {
		return nil, true, err
	}
	params := &mcp.ReadResourceParams{
		URI:            uri,
		InputResponses: req.Params.InputResponses,
		RequestState:   state,
	}
	var res *mcp.ReadResourceResult
	err = p.do(ctx, func(s *backendSession, f *frontCall) error {
		params.Meta = proxyMeta(ctx, f.token)
		res, err = s.cs.ReadResource(ctx, params)
		return err
	})
	if err != nil {
		return nil, true, backendError(b, err)
	}
	if len(res.Contents) == 0 && !res.NeedsInput() {
		return nil, true, &failure{call: b, err: fmt.Errorf("the proxy's backend returned no contents for %s", uri)}
	}
	// The front server decides its own cache hints.
	return &mcp.ReadResourceResult{
		Meta:          resultMeta(res.Meta),
		Contents:      res.Contents,
		InputRequests: res.InputRequests,
		RequestState:  sealState(ctx, b, res.RequestState),
	}, true, nil
}

// servesURI reports whether the backend lists a resource at uri or a
// template that matches it.
func (p *ProxyProvider) servesURI(ctx context.Context, uri string) (bool, error) {
	resources, err := p.ListResources(ctx)
	if err != nil {
		return false, err
	}
	if _, found := first(resources, func(r *mcp.Resource) bool { return r.URI == uri }); found {
		return true, nil
	}
	templates, err := p.ListResourceTemplates(ctx)
	if err != nil {
		return false, err
	}
	_, found := first(templates, func(t *mcp.ResourceTemplate) bool {
		parsed, err := parseTemplate(t.URITemplate)
		if err != nil {
			return true
		}
		_, matched := parsed.match(uri)
		return matched
	})
	return found, nil
}

// GetPrompt renders the backend's prompt, when the backend lists one by
// the name req gives.
func (p *ProxyProvider) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	b := binding{Method: "prompts/get", Name: calledName(ctx, req.Params.Name), Args: req.Params.Arguments}
	prompts, err := p.ListPrompts(ctx)
	if err != nil {
		return nil, true, &failure{call: b, err: err}
	}
	if _, found := first(prompts, func(t *mcp.Prompt) bool { return t.Name == req.Params.Name }); !found {
		return nil, false, nil
	}
	state, err := openState(ctx, b, req.Params.RequestState)
	if err != nil {
		return nil, true, err
	}
	params := &mcp.GetPromptParams{
		Name:           req.Params.Name,
		Arguments:      req.Params.Arguments,
		InputResponses: req.Params.InputResponses,
		RequestState:   state,
	}
	var res *mcp.GetPromptResult
	err = p.do(ctx, func(s *backendSession, f *frontCall) error {
		params.Meta = proxyMeta(ctx, f.token)
		res, err = s.cs.GetPrompt(ctx, params)
		return err
	})
	if err != nil {
		return nil, true, backendError(b, err)
	}
	return &mcp.GetPromptResult{
		Meta:          resultMeta(res.Meta),
		Description:   res.Description,
		Messages:      res.Messages,
		InputRequests: res.InputRequests,
		RequestState:  sealState(ctx, b, res.RequestState),
	}, true, nil
}

// backendError returns what the proxy reports for err, an error from the
// backend call b, as Python FastMCP's server reports an upstream error.
// The backend's JSON-RPC error, when there is one, stands for the whole
// error, since what go-sdk adds names only the method.
//
// A read or a prompt passes the backend's JSON-RPC error through with its
// code and message. A call makes it the failure of b, which the front
// server turns into a tool error and masks as it masks its own handlers'
// errors, except the missing-capability error, whose code the protocol
// requires. Any other error, such as a backend the proxy cannot reach,
// is the failure of b.
func backendError(b binding, err error) error {
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok {
		return &failure{call: b, err: err}
	}
	if b.Method != "tools/call" || rpcErr.Code == mcp.CodeMissingRequiredClientCapabilities {
		return rpcErr
	}
	return &failure{call: b, err: rpcErr}
}
