package fastmcp

import (
	"context"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// A Namespace prefixes the names and URIs of a provider's components, so
// that two providers, or two mounted servers, can serve components of the
// same name side by side. Python FastMCP's Namespace transform:
//
//   - a tool or prompt named "add" becomes "math_add" in Namespace("math");
//   - a resource or template at "data://info" becomes "data://math/info";
//   - a URI without "://", such as "urn:example:config", stays as it is.
//
// Resource links in tool results and prompt messages are rewritten into
// the namespace too, so a client can read what they point at. Give one to
// [Server.AddProvider] or [Server.Mount] with [WithNamespace], or wrap a
// provider with [Namespace.Provider].
type Namespace string

// Provider returns p with its components in the namespace. An empty
// namespace returns p itself. When p is a [SkillSource], so is the result,
// with each skill's path under the namespace, as its files' URIs are:
// skill://deploy/SKILL.md in Namespace("ops") is skill://ops/deploy/SKILL.md,
// the skill at path ops/deploy.
func (n Namespace) Provider(p Provider) Provider {
	if n == "" {
		return p
	}
	wrapped := &namespaced{inner: p, ns: n}
	if source, ok := p.(SkillSource); ok {
		return withSkills{wrapped, namespacedSkills{source, n}}
	}
	return wrapped
}

// Name returns name in the namespace, as a tool or prompt is listed.
func (n Namespace) Name(name string) string { return string(n) + "_" + name }

// URI returns uri in the namespace, as a resource or template is listed.
func (n Namespace) URI(uri string) string {
	m := uriPattern.FindStringSubmatch(uri)
	if m == nil {
		return uri
	}
	return m[1] + string(n) + "/" + m[2]
}

// uriPattern splits a URI into its scheme with "://" and the rest.
var uriPattern = regexp.MustCompile(`^([^:]+://)(.*)$`)

// innerName returns the name a namespaced name had, and false when name is
// not in the namespace.
func (n Namespace) innerName(name string) (string, bool) {
	return strings.CutPrefix(name, string(n)+"_")
}

// innerURI returns the URI a namespaced URI had, and false when uri is not
// in the namespace. A URI without "://" was not changed, so it is its own.
func (n Namespace) innerURI(uri string) (string, bool) {
	m := uriPattern.FindStringSubmatch(uri)
	if m == nil {
		return uri, true
	}
	rest, ok := strings.CutPrefix(m[2], string(n)+"/")
	return m[1] + rest, ok
}

// namespaced is a provider whose components are in a namespace.
type namespaced struct {
	inner Provider
	ns    Namespace
}

func (p *namespaced) servedServers() []*Server { return servedServers(p.inner) }

func (p *namespaced) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	tools, err := p.inner.ListTools(ctx)
	return renamed(tools, func(t *mcp.Tool) { t.Name = p.ns.Name(t.Name) }), err
}

func (p *namespaced) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	name, ok := p.ns.innerName(req.Params.Name)
	if !ok {
		return nil, false, nil
	}
	params := *req.Params
	params.Name = name
	inner := *req
	inner.Params = &params
	res, served, err := p.inner.CallTool(ctx, &inner)
	if r, ok := res.(*mcp.CallToolResult); ok && r != nil {
		c := *r
		c.Content = p.linksIn(r.Content)
		res = &c
	}
	return res, served, err
}

func (p *namespaced) lookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	inner, ok := p.ns.innerName(name)
	if !ok {
		return nil, false
	}
	return toolNamed(listedTool(ctx, p.inner, inner))(name)
}

func (p *namespaced) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	resources, err := p.inner.ListResources(ctx)
	return renamed(resources, func(r *mcp.Resource) { r.URI = p.ns.URI(r.URI) }), err
}

func (p *namespaced) ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	templates, err := p.inner.ListResourceTemplates(ctx)
	return renamed(templates, func(t *mcp.ResourceTemplate) { t.URITemplate = p.ns.URI(t.URITemplate) }), err
}

func (p *namespaced) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	uri, ok := p.ns.innerURI(req.Params.URI)
	if !ok {
		return nil, false, nil
	}
	params := *req.Params
	params.URI = uri
	inner := *req
	inner.Params = &params
	res, served, err := p.inner.ReadResource(ctx, &inner)
	// A result that asks for input has no contents, and must not get an
	// empty array in their place.
	if res == nil || res.Contents == nil {
		return res, served, err
	}
	// The contents name the URI they were read at, which the client knows
	// by its namespaced form.
	c := *res
	c.Contents = make([]*mcp.ResourceContents, len(res.Contents))
	for i, rc := range res.Contents {
		if rc != nil && rc.URI == uri {
			copied := *rc
			copied.URI = req.Params.URI
			rc = &copied
		}
		c.Contents[i] = rc
	}
	return &c, served, err
}

func (p *namespaced) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	prompts, err := p.inner.ListPrompts(ctx)
	return renamed(prompts, func(pr *mcp.Prompt) { pr.Name = p.ns.Name(pr.Name) }), err
}

func (p *namespaced) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	name, ok := p.ns.innerName(req.Params.Name)
	if !ok {
		return nil, false, nil
	}
	params := *req.Params
	params.Name = name
	inner := *req
	inner.Params = &params
	res, served, err := p.inner.GetPrompt(ctx, &inner)
	// A result that asks for input has no messages, and must not get an
	// empty array in their place.
	if res == nil || res.Messages == nil {
		return res, served, err
	}
	c := *res
	c.Messages = make([]*mcp.PromptMessage, len(res.Messages))
	for i, m := range res.Messages {
		if link, ok := m.Content.(*mcp.ResourceLink); ok {
			copied := *m
			copied.Content = p.link(link)
			m = &copied
		}
		c.Messages[i] = m
	}
	return &c, served, err
}

func (p *namespaced) Start(ctx context.Context) error { return p.inner.Start(ctx) }

func (p *namespaced) Stop(ctx context.Context) error { return p.inner.Stop(ctx) }

// linksIn returns content with each resource link's URI in the namespace.
func (p *namespaced) linksIn(content []mcp.Content) []mcp.Content {
	// A result that asks for input has no content, and must not get an
	// empty array in its place.
	if content == nil {
		return nil
	}
	out := make([]mcp.Content, len(content))
	for i, c := range content {
		if link, ok := c.(*mcp.ResourceLink); ok {
			c = p.link(link)
		}
		out[i] = c
	}
	return out
}

func (p *namespaced) link(l *mcp.ResourceLink) *mcp.ResourceLink {
	c := *l
	c.URI = p.ns.URI(l.URI)
	return &c
}

// namespacedSkills is a [SkillSource] whose paths are in a namespace.
type namespacedSkills struct {
	source SkillSource
	ns     Namespace
}

// Skills returns the source's skills with each path in the namespace.
func (p namespacedSkills) Skills(ctx context.Context) (map[string]*skills.Skill, error) {
	catalog, err := p.source.Skills(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*skills.Skill, len(catalog))
	for path, skill := range catalog {
		out[string(p.ns)+"/"+path] = skill
	}
	return out, nil
}

// renamed returns copies of items, each changed by rename, so that a
// provider's own values are never changed.
func renamed[T any](items []*T, rename func(*T)) []*T {
	out := make([]*T, len(items))
	for i, item := range items {
		c := *item
		rename(&c)
		out[i] = &c
	}
	return out
}
