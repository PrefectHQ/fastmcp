package fastmcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// componentKinds are the kinds of component a [Match] can name, as the
// first part of a component key names them.
var componentKinds = []string{"tool", "resource", "template", "prompt"}

// A Match selects components for [Server.Enable] and [Server.Disable], as
// the keyword arguments of Python FastMCP's enable and disable do. A
// component matches when it meets every criterion that is set: criteria
// narrow each other, so Names and Tags together select the components
// that have one of the names and one of the tags. A Match with no
// criterion set matches nothing, unless All is set.
type Match struct {
	// Names selects components by name, and resources and templates by
	// URI or URI template too. Nil leaves names unrestricted; an empty,
	// non-nil slice matches nothing.
	Names []string
	// Keys selects components by key, such as "tool:search@" for an
	// unversioned tool and "tool:search@2.0" for version 2.0 of one. See
	// [ComponentKey]. Nil leaves keys unrestricted; an empty, non-nil
	// slice matches nothing.
	Keys []string
	// Version selects components whose version it matches. An
	// unversioned component never matches a Version.
	Version *VersionSpec
	// Tags selects components that have at least one of the tags. Empty
	// leaves tags unrestricted.
	Tags []string
	// Components selects components of these kinds: "tool", "resource",
	// "template", or "prompt". Empty selects every kind.
	Components []string
	// All matches every component, whatever the other criteria say.
	All bool
}

// A visibilityRule marks the components a Match selects as enabled or
// disabled. Rules apply in order, and the last one that matches a
// component decides, as Python FastMCP's stacked Visibility transforms do.
type visibilityRule struct {
	enabled bool
	match   Match
}

// Enable marks the components m matches as enabled, overriding earlier
// calls to [Server.Disable] for them. Python FastMCP's enable. The server
// tells listening clients that the lists may have changed; a client hears
// of it only when a list it may see did change.
//
// Enable panics when m names a kind of component that does not exist.
func (s *Server) Enable(m Match) { s.addVisibility(true, m) }

// EnableOnly switches the server to an allowlist: it disables every
// component, then enables the components m matches. Python FastMCP's
// enable(only=True). Later calls to [Server.Enable] and [Server.Disable]
// still apply on top of it.
func (s *Server) EnableOnly(m Match) {
	s.addVisibility(false, Match{All: true}, visibilityRule{true, m})
}

// Disable marks the components m matches as disabled. Python FastMCP's
// disable. A disabled component is served as if it were not registered:
// lists leave it out, a call, read, get, or completion that names it gets
// the error an unknown name gets, and a resource-updated notification for
// it is not sent. Disabling applies to every component the server serves,
// its own, its providers', and mounted servers', by the names and URIs
// its clients see.
//
// When the newest version of a component is disabled, lists show and
// requests reach the newest version that is not, unless a request names a
// version. See [Versioned].
//
// Disable panics when m names a kind of component that does not exist.
func (s *Server) Disable(m Match) { s.addVisibility(false, m) }

// addVisibility appends a rule that marks what m matches with enabled,
// then any further rules, and tells listeners the lists changed.
func (s *Server) addVisibility(enabled bool, m Match, more ...visibilityRule) {
	rules := append([]visibilityRule{{enabled, m}}, more...)
	for _, r := range rules {
		r.match.check(s)
	}
	s.mu.Lock()
	s.visibility = append(s.visibility, rules...)
	s.mu.Unlock()
	s.changes.publish(everythingChanged)
}

// check panics when m names an unknown kind of component, and logs a
// warning for each key that cannot match because it lacks the "@" that
// every key has, as Python FastMCP warns.
func (m Match) check(s *Server) {
	for _, kind := range m.Components {
		if !slices.Contains(componentKinds, kind) {
			panic(fmt.Sprintf(`fastmcp: %q is not a kind of component; use "tool", "resource", "template", or "prompt"`, kind))
		}
	}
	for _, key := range m.Keys {
		if !strings.Contains(key, "@") {
			s.logger().Warn("fastmcp: a component key without the '@' version delimiter matches nothing; an unversioned component's key ends in '@'", "key", key)
		}
	}
}

// visibilityRules returns the rules that apply to the request in ctx, in
// the order they apply: the server's own, then those of the caller (see
// EnableComponents), which override them.
func (s *Server) visibilityRules(ctx context.Context) []visibilityRule {
	s.mu.Lock()
	rules := s.visibility
	s.mu.Unlock()
	return slices.Concat(rules, s.callerRules(ctx))
}

// A componentView is what visibility rules read of a component.
type componentView struct {
	kind string
	// name is the component's name; address is its name for tools and
	// prompts, its URI for resources, and its URI template for templates.
	name, address string
	version       string
	tags          []string
}

// ComponentKey returns the key that [Match.Keys] selects a component by:
// its kind ("tool", "resource", "template", or "prompt"), its name or URI or URI template, an "@", and its version,
// which is empty for an unversioned component, as Python FastMCP's
// component.key is. The "@" is always there, because a URI may hold one;
// the version is what follows the last "@".
func ComponentKey(kind, address, version string) string {
	return kind + ":" + address + "@" + version
}

// viewOf returns what rules read of a listed component: an *mcp.Tool,
// *mcp.Prompt, *mcp.Resource, or *mcp.ResourceTemplate.
func viewOf(item any) componentView {
	switch c := item.(type) {
	case *mcp.Tool:
		return componentView{"tool", c.Name, c.Name, ComponentVersion(c.Meta), ComponentTags(c.Meta)}
	case *mcp.Prompt:
		return componentView{"prompt", c.Name, c.Name, ComponentVersion(c.Meta), ComponentTags(c.Meta)}
	case *mcp.Resource:
		return componentView{"resource", c.Name, c.URI, ComponentVersion(c.Meta), ComponentTags(c.Meta)}
	}
	t, _ := item.(*mcp.ResourceTemplate)
	return componentView{"template", t.Name, t.URITemplate, ComponentVersion(t.Meta), ComponentTags(t.Meta)}
}

// matches reports whether m selects the component, as Python FastMCP's
// Visibility._matches does.
func (m Match) matches(c componentView) bool {
	switch {
	case m.All:
		return true
	case m.Names == nil && m.Keys == nil && m.Version == nil && len(m.Tags) == 0 && len(m.Components) == 0:
		return false
	case len(m.Components) > 0 && !slices.Contains(m.Components, c.kind):
		return false
	case m.Keys != nil && !slices.Contains(m.Keys, ComponentKey(c.kind, c.address, c.version)):
		return false
	case m.Names != nil && !slices.Contains(m.Names, c.name) && !slices.Contains(m.Names, c.address):
		return false
	case m.Version != nil && !m.Version.matchesVersioned(c.version):
		return false
	}
	return len(m.Tags) == 0 || slices.ContainsFunc(m.Tags, func(tag string) bool { return slices.Contains(c.tags, tag) })
}

// disabled reports whether the request in ctx may not use item, a
// component as the server's routing finds it, below its transforms: the
// version filters refuse its version, or the visibility rules disable it
// in every form the transforms serve it in (see transformedViews). The
// routing needs the underlying component for any enabled alias. It checks
// each served form separately with hiddenAsServed.
func (s *Server) disabled(ctx context.Context, item any) bool {
	if rules := s.visibilityRules(ctx); len(rules) > 0 {
		// A component whose transformed form is unknown is disabled.
		views := s.transformedViews(ctx, item)
		if alias := s.alias(ctx); alias != "" && len(views) > 1 && views[0].version != "" {
			if served, found := first(views, func(v componentView) bool { return v.serves(alias) }); found {
				views = []componentView{served}
			}
		}
		if !slices.ContainsFunc(views, func(v componentView) bool { return !rulesHide(rules, v) }) {
			return true
		}
	}
	return !s.versionsAllow(viewOf(item))
}

// rulesHide reports whether rules, applied in order, leave the component
// disabled.
func rulesHide(rules []visibilityRule, c componentView) bool {
	enabled := true
	for _, r := range rules {
		if r.match.matches(c) {
			enabled = r.enabled
		}
	}
	return !enabled
}

// hiddenAsServed reports whether the visibility rules disable item, a
// component as the server's transforms serve it.
func (s *Server) hiddenAsServed(ctx context.Context, item any) bool {
	return rulesHide(s.visibilityRules(ctx), viewOf(item))
}

// filtersComponents reports whether any visibility rule or version
// filter applies to the request in ctx. Without one, nothing is disabled,
// and finding the component a request reaches would be wasted work.
func (s *Server) filtersComponents(ctx context.Context) bool {
	return len(s.visibilityRules(ctx)) > 0 || s.hasVersionFilters()
}

// disabledItem reports whether item, a listed component, is disabled for
// the request in ctx.
func disabledItem[T any](ctx context.Context, s *Server, item T) bool {
	return s.disabled(ctx, any(item))
}

// sdkTool returns the tool by name in the SDK's registry, which holds the
// server's own tools and any added through [Server.MCP].
func (s *Server) sdkTool(ctx context.Context, session *mcp.ServerSession, extra *mcp.RequestExtra, name string) (*mcp.Tool, bool) {
	return cachedTool(ctx, sdkListKey{s, session}, name, func() []*mcp.Tool {
		res, _ := s.sdk(ctx, "tools/list", &mcp.ListToolsRequest{Session: s.sessionOr(session), Extra: extra, Params: &mcp.ListToolsParams{}})
		list, _ := res.(*mcp.ListToolsResult)
		return list.Tools
	})
}

// sdkListKey and boundListKey key a server's SDK list, and its list with
// the tools that bind headers as their authors wrote them, in a lookup
// cache.
type (
	sdkListKey struct {
		server  *Server
		session *mcp.ServerSession
	}
	boundListKey struct {
		server  *Server
		session *mcp.ServerSession
	}
)

// sessionOr returns session, or when it is nil, as it is for a check
// made outside a request, a session of s's SDK server, which the SDK
// needs to answer a list. The SDK lists its registry whole, in one page,
// and fails only for a bad cursor, which these lists do not send.
func (s *Server) sessionOr(session *mcp.ServerSession) *mcp.ServerSession {
	if session != nil {
		return session
	}
	return s.mountSession()
}

// sdkResources returns the fixed resources and templates in the SDK's
// registry, the templates as their authors wrote them.
func (s *Server) sdkResources(ctx context.Context) ([]*mcp.Resource, []*mcp.ResourceTemplate) {
	session := s.mountSession()
	res, _ := s.sdk(ctx, "resources/list", &mcp.ListResourcesRequest{Session: session, Params: &mcp.ListResourcesParams{}})
	resources, _ := res.(*mcp.ListResourcesResult)
	res, _ = s.advertiseTemplates(s.sdk)(ctx, "resources/templates/list", &mcp.ListResourceTemplatesRequest{Session: session, Params: &mcp.ListResourceTemplatesParams{}})
	templates, _ := res.(*mcp.ListResourceTemplatesResult)
	return resources.Resources, templates.ResourceTemplates
}

// listedReader returns the fixed resource or the first matching template
// p lists for uri. The mounted server must actually route to the same
// component, even if several of its templates match.
func listedReader(ctx context.Context, p Provider, uri string) (any, bool) {
	if r, found := fixedResource(ctx, p, uri); found {
		return r, true
	}
	templates, _ := p.ListResourceTemplates(ctx)
	return first(templates, func(t *mcp.ResourceTemplate) bool { return t != nil && templateMatches(t.URITemplate, uri) })
}

// providerReadDisabled identifies a disabled reader. An unlisted resource
// is judged by its URI alone and cannot have a mounted twin.
func (s *Server) providerReadDisabled(ctx context.Context, p Provider, uri string) (componentView, bool) {
	if !s.filtersComponents(ctx) {
		return componentView{}, false
	}
	if item, found := listedReader(ctx, p, uri); found {
		return viewOf(item), s.disabled(ctx, item)
	}
	return componentView{}, disabledItem(ctx, s, &mcp.Resource{URI: uri})
}

// templateMatches reports whether the URI template matches uri. A
// template that does not parse matches nothing.
func templateMatches(template, uri string) bool {
	parsed, err := parseTemplate(template)
	if err != nil {
		return false
	}
	_, matched := parsed.match(uri)
	return matched
}

type readVisibility[T any] struct {
	disabled bool
	// A component being removed has no identity eligible for a twin.
	twin *T
}

// ownReadDisabled reports, for a read of uri, whether the server's own
// fixed resource at uri is disabled for the request in ctx, when fixed
// says there is one, and which of routes, the server's own templates, are.
// The components are judged as the SDK lists them; one it no longer lists,
// because it is being removed, counts as disabled, so a rule never lapses
// while a removal is under way.
func (s *Server) ownReadDisabled(ctx context.Context, uri string, fixed bool, routes []*templateRoute) (readVisibility[mcp.Resource], []readVisibility[mcp.ResourceTemplate]) {
	off := make([]readVisibility[mcp.ResourceTemplate], len(routes))
	if !s.filtersComponents(ctx) {
		return readVisibility[mcp.Resource]{}, off
	}
	resources, templates := s.sdkResources(ctx)
	var fixedOff readVisibility[mcp.Resource]
	if fixed {
		r, found := first(resources, func(r *mcp.Resource) bool { return r.URI == uri })
		fixedOff.disabled = !found || disabledItem(ctx, s, r)
		if found && fixedOff.disabled {
			fixedOff.twin = r
		}
	}
	for i, route := range routes {
		t, found := first(templates, func(t *mcp.ResourceTemplate) bool { return t.URITemplate == route.authored })
		off[i].disabled = !found || disabledItem(ctx, s, t)
		if found && off[i].disabled {
			off[i].twin = t
		}
	}
	return fixedOff, off
}

// sdkReadDisabled identifies a disabled resource or template registered
// through Server.MCP after the server has checked its own routes.
func (s *Server) sdkReadDisabled(ctx context.Context, uri string) (componentView, bool) {
	if !s.filtersComponents(ctx) {
		return componentView{}, false
	}
	resources, templates := s.sdkResources(ctx)
	if r, found := first(resources, func(r *mcp.Resource) bool { return r.URI == uri }); found {
		return viewOf(r), disabledItem(ctx, s, r)
	}
	for _, t := range templates {
		if !s.isRegistered("resource template", t.URITemplate) && templateMatches(t.URITemplate, uri) && disabledItem(ctx, s, t) {
			return viewOf(t), true
		}
	}
	return componentView{}, false
}

// readDisabled reports whether a read of uri by the request in ctx would
// reach a component that is disabled for it, wherever the read would go.
// readCheck uses it, so that skills and resource-updated notifications
// leave such a resource out.
func (s *Server) readDisabled(ctx context.Context, uri string, providers []Provider) bool {
	own := s.ownRead(ctx, uri)
	if own.refused {
		return s.twinReader(ctx, uri, own.twin, providers) == nil
	}
	if own.fixed || slices.ContainsFunc(own.routes, func(r *templateRoute) bool { return r.matches(uri) }) {
		return false
	}
	if item, disabled := s.sdkReadDisabled(ctx, uri); disabled {
		return s.twinReader(ctx, uri, item, providers) == nil
	}
	if entries := s.versioned.reader(uri); len(entries) > 0 {
		if _, ok := s.versioned.choose(ctx, entries, VersionSpec{}, false); !ok {
			item := s.versioned.disabledTemplate(ctx, entries, VersionSpec{}, false)
			return s.twinReader(ctx, uri, item, providers) == nil
		}
	}
	if !s.filtersComponents(ctx) {
		return false
	}
	for _, p := range providers {
		if item, disabled := s.providerReadDisabled(ctx, p, uri); disabled {
			return s.twinReader(ctx, uri, item, providers) == nil
		}
	}
	return false
}
