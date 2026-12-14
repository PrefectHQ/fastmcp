package fastmcp

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A skill catalog checks many URIs against the same provider lists.
// Keep the lists local to that catalog so every file sees the same
// definitions and the next request still sees live provider changes.
type listedResources struct {
	Provider
	resources func() ([]*mcp.Resource, error)
	templates func() ([]*mcp.ResourceTemplate, error)
}

func (p listedResources) ListResources(context.Context) ([]*mcp.Resource, error) {
	return p.resources()
}

func (p listedResources) ListResourceTemplates(context.Context) ([]*mcp.ResourceTemplate, error) {
	return p.templates()
}

func (s *Server) catalogProviders(ctx context.Context) []Provider {
	providers := s.currentProviders()
	if !s.filtersComponents(ctx) {
		return providers
	}
	for i, p := range providers {
		providers[i] = listedResources{
			Provider:  p,
			resources: sync.OnceValues(func() ([]*mcp.Resource, error) { return p.ListResources(ctx) }),
			templates: sync.OnceValues(func() ([]*mcp.ResourceTemplate, error) { return p.ListResourceTemplates(ctx) }),
		}
	}
	return providers
}

func (p listedResources) servedServers() []*Server { return servedServers(p.Provider) }

func (p listedResources) toolOwner(ctx context.Context, name string, path *toolPath) bool {
	return follow(ctx, p.Provider, name, path)
}
