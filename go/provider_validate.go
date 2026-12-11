package fastmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// listedTool returns the tool by name that p lists, and false when p does
// not list one or its list fails. A provider may still serve a call for a
// tool it does not list; such a call is not checked.
func listedTool(ctx context.Context, p Provider, name string) (*mcp.Tool, bool) {
	if l, ok := p.(toolLooker); ok {
		return l.lookupTool(ctx, name)
	}
	tools, err := p.ListTools(ctx)
	if err != nil {
		return nil, false
	}
	return first(tools, func(t *mcp.Tool) bool { return t != nil && t.Name == name })
}

// toolLookups remembers, for one request, the tools that providers were
// found to list, so that a call that passes through mounted servers asks
// each provider once: the parent's check of a call into a mounted server
// asks the providers the mounted server's routing asks again.
type toolLookups struct {
	mu    sync.Mutex
	found map[toolLookup]foundTool
}

// toolLookup is one provider of one server, by its position in the
// server's providers, which only grow, and a tool name.
type toolLookup struct {
	server   *Server
	provider int
	name     string
}

type foundTool struct {
	tool  *mcp.Tool
	found bool
}

type toolLookupsKey struct{}

// withToolLookups gives ctx a lookup cache, unless it has one.
func withToolLookups(ctx context.Context) context.Context {
	if _, ok := ctx.Value(toolLookupsKey{}).(*toolLookups); ok {
		return ctx
	}
	return context.WithValue(ctx, toolLookupsKey{}, &toolLookups{found: map[toolLookup]foundTool{}})
}

// providerTool returns what listedTool returns for p, the provider at
// index i of s's providers, once per request whose ctx has a cache.
func (s *Server) providerTool(ctx context.Context, i int, p Provider, name string) (*mcp.Tool, bool) {
	cache, ok := ctx.Value(toolLookupsKey{}).(*toolLookups)
	if !ok {
		return listedTool(ctx, p, name)
	}
	key := toolLookup{s, i, name}
	cache.mu.Lock()
	hit, cached := cache.found[key]
	cache.mu.Unlock()
	if cached {
		return hit.tool, hit.found
	}
	tool, found := listedTool(ctx, p, name)
	cache.mu.Lock()
	cache.found[key] = foundTool{tool, found}
	cache.mu.Unlock()
	return tool, found
}

// A toolLooker finds one of its tools by name without listing them as a
// client's tools/list does. A mounted server lists without running its
// middleware, as a lookup does, so checking a call does not show the
// child's middleware a tools/list the client never sent.
type toolLooker interface {
	lookupTool(ctx context.Context, name string) (*mcp.Tool, bool)
}

// checkProviderCall holds a call of a provider's tool to what a local tool
// gets before its handler runs: the Mcp-Param-* headers must mirror the
// arguments, and the arguments must satisfy the input schema the provider
// lists. A header mismatch is the protocol's HeaderMismatch error, and HTTP
// status 400 where the endpoint reads it. Arguments the schema refuses are
// a tool error with the validator's message, as for a local tool. The
// arguments go to the provider as the client sent them: defaults are
// checked but not filled in, which is the provider's own business.
func (s *Server) checkProviderCall(ctx context.Context, req *mcp.CallToolRequest, tool *mcp.Tool) error {
	if err := checkParamHeaders(sentRequest(ctx, req), tool); err != nil {
		return refuseWithStatus(ctx, http.StatusBadRequest, err)
	}
	input, err := providerSchema(tool.InputSchema)
	if err != nil {
		// The provider validates the call itself, as a proxy's upstream
		// server does, so a schema this server cannot resolve, such as one
		// with a remote $ref, does not block it.
		s.logger().Warn("fastmcp: a provider's tool has an input schema the server cannot check; passing the call on unchecked",
			"tool", tool.Name, "error", err)
		return nil
	}
	if _, err := input.Apply(req.Params.Arguments); err != nil {
		b := binding{Method: "tools/call", Name: req.Params.Name}
		return &failure{call: b, err: &Error{err: fmt.Errorf("invalid arguments: %w", err)}}
	}
	return nil
}

// providerSchema resolves a listed input schema, which a provider may give
// as a *jsonschema.Schema or as anything that marshals to one.
func providerSchema(given any) (*schema.Schema, error) {
	if js, ok := given.(*jsonschema.Schema); ok {
		return schema.From(js)
	}
	raw, err := json.Marshal(given)
	if err != nil {
		return nil, err
	}
	var js jsonschema.Schema
	if err := json.Unmarshal(raw, &js); err != nil {
		return nil, err
	}
	return schema.From(&js)
}
