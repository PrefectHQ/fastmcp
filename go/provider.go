package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A Provider serves components that live outside the server's own
// registry, such as the tools of a mounted server, a proxy, or an OpenAPI
// document. Add one with [Server.AddProvider].
//
// The server asks its providers on every request, so what a provider
// serves can change at any time. The server's own components come first,
// including any added directly through [Server.MCP], and then each
// provider's in the order they were added. The list methods merge them in
// that order, keep the first component of each name or URI, sort by it,
// and page the result. A call, read, or get goes to the server's own
// component when it has one by that name or URI, and otherwise to the
// first provider that reports it served the request, so the component a
// list shows is the one that runs.
//
// A provider has a lifespan: [Server.Start] starts the providers added
// before it, after the extensions, and [Server.Shutdown] stops them,
// before the extensions.
//
// Embed [BaseProvider] in a provider's type, to get a default for every
// method and override only what the provider serves. Later versions may
// add methods to Provider, with defaults on BaseProvider, so a type that
// embeds it keeps compiling.
type Provider interface {
	// ListTools returns every tool the provider serves.
	ListTools(ctx context.Context) ([]*mcp.Tool, error)
	// CallTool calls the tool req names, and reports false when the
	// provider has no tool by that name. A served call returns an
	// [*mcp.CallToolResult] or another result type an extension defines.
	CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error)
	// ListResources returns every fixed resource the provider serves.
	ListResources(ctx context.Context) ([]*mcp.Resource, error)
	// ListResourceTemplates returns every resource template the provider
	// serves.
	ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error)
	// ReadResource reads the resource at the URI req names, and reports
	// false when the provider serves nothing there.
	ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error)
	// ListPrompts returns every prompt the provider serves.
	ListPrompts(ctx context.Context) ([]*mcp.Prompt, error)
	// GetPrompt renders the prompt req names, and reports false when the
	// provider has no prompt by that name.
	GetPrompt(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error)
	// Start opens what the provider needs to serve, such as a connection
	// to an upstream server. ctx bounds starting only. When one Start
	// fails, the server stops the extensions and providers that started
	// and does not serve.
	Start(ctx context.Context) error
	// Stop closes what Start opened. The server calls it once when it
	// stops serving, after every handler has returned.
	Stop(ctx context.Context) error
}

// BaseProvider implements every method of [Provider] for a provider that
// serves nothing: each list is empty, each call, read, and get reports
// false, and its lifespan starts and stops nothing. Embed it in a
// provider's type.
type BaseProvider struct{}

// ListTools returns no tools.
func (BaseProvider) ListTools(context.Context) ([]*mcp.Tool, error) { return nil, nil }

// CallTool reports false.
func (BaseProvider) CallTool(context.Context, *mcp.CallToolRequest) (mcp.Result, bool, error) {
	return nil, false, nil
}

// ListResources returns no resources.
func (BaseProvider) ListResources(context.Context) ([]*mcp.Resource, error) { return nil, nil }

// ListResourceTemplates returns no templates.
func (BaseProvider) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return nil, nil
}

// ReadResource reports false.
func (BaseProvider) ReadResource(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return nil, false, nil
}

// ListPrompts returns no prompts.
func (BaseProvider) ListPrompts(context.Context) ([]*mcp.Prompt, error) { return nil, nil }

// GetPrompt reports false.
func (BaseProvider) GetPrompt(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	return nil, false, nil
}

// Start does nothing.
func (BaseProvider) Start(context.Context) error { return nil }

// Stop does nothing.
func (BaseProvider) Stop(context.Context) error { return nil }

// AddProvider adds p to the server's providers, after those added before
// it. A provider can be added at any time, including while the server is
// serving; the next list includes its components. [Server.Start] does not
// start a provider added after it has run, as Python FastMCP does not, so
// a provider that needs its lifespan is added before the server starts.
//
// [WithNamespace] serves p's components in a [Namespace], and
// [WithToolNames] renames its tools. AddProvider panics when p serves s's
// own components, through a server mounted on s or below it, because a
// request would loop.
func (s *Server) AddProvider(p Provider, opts ...ProviderOption) {
	var cfg providerConfig
	for _, o := range opts {
		o(&cfg)
	}
	p = cfg.wrap(p)
	composing.Lock()
	if serves(p, s) {
		composing.Unlock()
		panic("fastmcp: the provider serves this server's own components, so a request would loop")
	}
	s.mu.Lock()
	s.providers = append(s.providers, p)
	s.hasMounts = s.hasMounts || len(servedServers(p)) != 0
	s.mu.Unlock()
	s.forwardChanges(p)
	composing.Unlock()
	s.changes.publish(everythingChanged)
}

// currentProviders returns a copy of the provider list, so that a request
// does not hold the lock while a provider runs.
func (s *Server) currentProviders() []Provider {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The server's own versioned components come first, beside its
	// unversioned ones; see versionedComponents.
	return append([]Provider{s.versioned}, s.providers...)
}
