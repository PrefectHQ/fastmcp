package fastmcp

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Versioned gives a tool, resource, resource template, or prompt a
// version, which clients see in _meta.fastmcp.version, as Python
// FastMCP's version= does. Several versions of one component can be
// registered under one name or URI, and each version keeps its own
// handler, schema, tags, and auth checks:
//
//   - Lists show one entry per name or URI: the newest version the caller
//     may use, with every version the caller may use, newest first, in
//     _meta.fastmcp.versions.
//   - A request reaches that newest version, or the version it names in
//     _meta.fastmcp.version: a string names one version, and an object
//     with "eq", "gte", or "lt" names the newest version in a range. A
//     request for a version that is not served, or that the caller may not
//     use, gets the error an unknown name gets.
//   - Versions order as [CompareVersions] orders them.
//
// A name or URI holds either versioned components or one unversioned
// component: registering one kind where the other is registered panics,
// as Python FastMCP refuses it. Registering a version that is already
// registered follows [WithOnDuplicate]. Versioned panics when version is
// empty or holds an "@", which separates the version in a
// [ComponentKey].
func Versioned(version string) ComponentOption {
	if version == "" || strings.Contains(version, "@") {
		panic(fmt.Sprintf("fastmcp: version %q must be a non-empty string without '@'", version))
	}
	return func(c *componentConfig) {
		c.meta = withNested(maps.Clone(c.meta), "fastmcp", "version", version)
	}
}

// ComponentVersion returns the version of a component, given its _meta,
// or "" when the component has none. See [Versioned].
func ComponentVersion(meta mcp.Meta) string {
	ns, _ := meta["fastmcp"].(map[string]any)
	version, _ := ns["version"].(string)
	return version
}

// A VersionFilter limits the versions a server serves, Python FastMCP's
// VersionFilter. A component whose version is outside the range is served
// as if it were not registered, and lists and requests that name no
// version reach the newest version inside it. Unlike [Server.Disable],
// [Server.Enable] cannot override a filter.
type VersionFilter struct {
	// GTE lets through versions at or above it, and LT versions below it.
	// At least one must be set.
	GTE, LT string
	// ExcludeUnversioned leaves out components that have no version,
	// which a filter lets through by default.
	ExcludeUnversioned bool
}

// AddVersionFilter limits the versions s serves to those f lets through,
// and tells listening clients that the lists may have changed. Several
// filters all apply. AddVersionFilter panics when f sets neither GTE nor
// LT.
func (s *Server) AddVersionFilter(f VersionFilter) {
	if f.GTE == "" && f.LT == "" {
		panic("fastmcp: a VersionFilter needs GTE or LT")
	}
	s.mu.Lock()
	s.versionFilters = append(s.versionFilters, f)
	s.mu.Unlock()
	s.changes.publish(everythingChanged)
}

// lets reports whether f lets a component of the version through.
func (f VersionFilter) lets(version string) bool {
	if version == "" {
		return !f.ExcludeUnversioned
	}
	return VersionSpec{GTE: f.GTE, LT: f.LT}.Matches(version)
}

// versionsAllow reports whether every version filter lets c through.
func (s *Server) versionsAllow(c componentView) bool {
	s.mu.Lock()
	filters := s.versionFilters
	s.mu.Unlock()
	return !slices.ContainsFunc(filters, func(f VersionFilter) bool { return !f.lets(c.version) })
}

// hasVersionFilters reports whether s has any version filter.
func (s *Server) hasVersionFilters() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.versionFilters) > 0
}

// requestedVersion returns the versions a request asks for in
// _meta.fastmcp.version, and false when it asks for none or the value is
// not a string or an object of strings, which Python FastMCP ignores too.
func requestedVersion(meta mcp.Meta) (VersionSpec, bool) {
	ns, _ := meta["fastmcp"].(map[string]any)
	switch v := ns["version"].(type) {
	case string:
		return VersionSpec{EQ: v}, true
	case map[string]any:
		var spec VersionSpec
		for key, field := range map[string]*string{"gte": &spec.GTE, "lt": &spec.LT, "eq": &spec.EQ} {
			raw, present := v[key]
			text, isString := raw.(string)
			if present && raw != nil && !isString {
				return VersionSpec{}, false
			}
			*field = text
		}
		return spec, !spec.isZero()
	}
	return VersionSpec{}, false
}

// A versionEntry is one version of one of the server's own components.
type versionEntry struct {
	version string
	// def is the component as lists show it: an *mcp.Tool, *mcp.Prompt,
	// *mcp.Resource, or *mcp.ResourceTemplate.
	def    any
	hints  toolHints
	checks []AuthCheck
	call   mcp.ToolHandler
	get    mcp.PromptHandler
	// read reads a fixed resource or a template's resource, and reports
	// false when a template does not match the URI.
	read func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error)
	// matches reports whether a template matches a URI; it is nil for
	// other kinds.
	matches    func(uri string) bool
	completers map[string]CompleteFunc
}

// versionedComponents serves the server's own components that have a
// version. It is the first of the server's providers, so its components
// sit beside the server's unversioned ones, which share no name or URI
// with them, and go through every check a provider's do.
type versionedComponents struct {
	BaseProvider
	s  *Server
	mu sync.Mutex
	// byKey holds each component's versions, newest first, and keys the
	// components in registration order, which templates are matched in.
	byKey map[componentKey][]*versionEntry
	keys  []componentKey
}

func newVersionedComponents(s *Server) *versionedComponents {
	return &versionedComponents{s: s, byKey: map[componentKey][]*versionEntry{}}
}

// has reports whether any version is registered under kind and key.
func (v *versionedComponents) has(kind, key string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.byKey[componentKey{kind, key}]) > 0
}

// add registers e under kind and key, following the server's duplicate
// behavior for a version that is already there, and reports whether it
// did. The caller holds s.adding.
func (v *versionedComponents) add(kind, key string, e *versionEntry) bool {
	if key == listChangedSentinel {
		panic(fmt.Sprintf("fastmcp: %s %q is reserved for list-changed notifications", kind, key))
	}
	if v.s.isRegistered(kind, key) {
		panic(fmt.Sprintf("fastmcp: %s %q: cannot add a versioned component where an unversioned one is registered", kind, key))
	}
	k := componentKey{kind, key}
	v.mu.Lock()
	defer v.mu.Unlock()
	entries := v.byKey[k]
	i := slices.IndexFunc(entries, func(old *versionEntry) bool { return old.version == e.version })
	if i >= 0 {
		switch v.s.cfg.onDuplicate {
		case DuplicateError:
			panic(fmt.Sprintf("fastmcp: %s %q version %q is already registered", kind, key, e.version))
		case DuplicateIgnore:
			return false
		case DuplicateWarn:
			v.s.logger().Warn("fastmcp: replacing a component registered under the same key and version", "kind", kind, "key", key, "version", e.version)
		case DuplicateReplace:
		}
		entries = slices.Delete(slices.Clone(entries), i, i+1)
	}
	if len(entries) == 0 && i < 0 {
		v.keys = append(v.keys, k)
	}
	entries = append(slices.Clone(entries), e)
	slices.SortStableFunc(entries, func(a, b *versionEntry) int { return compareVersionSort(b.version, a.version) })
	v.byKey[k] = entries
	v.s.listens.registered(kind, key+"@"+e.version)
	return true
}

// remove removes the version of the component under kind and key, or
// every version when version is "", and reports whether it removed any.
func (v *versionedComponents) remove(kind, key, version string) bool {
	k := componentKey{kind, key}
	v.mu.Lock()
	entries := v.byKey[k]
	var gone []string
	kept := slices.DeleteFunc(slices.Clone(entries), func(e *versionEntry) bool {
		if version == "" || e.version == version {
			gone = append(gone, key+"@"+e.version)
			return true
		}
		return false
	})
	removed := len(gone) > 0
	if len(kept) == 0 {
		delete(v.byKey, k)
		v.keys = slices.DeleteFunc(v.keys, func(other componentKey) bool { return other == k })
	} else {
		v.byKey[k] = kept
	}
	v.mu.Unlock()
	if removed {
		v.s.listens.registered(kind, gone...)
		v.s.changed(kind)
	}
	return removed
}

// versionsOf returns the versions of the component under kind and key,
// newest first.
func (v *versionedComponents) versionsOf(kind, key string) []*versionEntry {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.byKey[componentKey{kind, key}]
}

// keysOf returns the keys of kind, in registration order.
func (v *versionedComponents) keysOf(kind string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var keys []string
	for _, k := range v.keys {
		if k.kind == kind {
			keys = append(keys, k.key)
		}
	}
	return keys
}

// usable reports whether the request in ctx may use e: the server's
// visibility rules and version filters leave it enabled, and its auth
// checks pass.
func (v *versionedComponents) usable(ctx context.Context, e *versionEntry) bool {
	if v.s.disabled(ctx, e.def) {
		return false
	}
	return len(e.checks) == 0 || !(componentAuth{e.checks, e.def}).denies(ctx)
}

// choose returns the version of entries that a request in ctx reaches.
// Without a requested version it is the newest the caller may use. With
// one, it is the newest the spec and the version filters let through, as
// Python FastMCP picks it, and nothing when the caller may not use that
// one: a request that names versions does not fall back to others.
func (v *versionedComponents) choose(ctx context.Context, entries []*versionEntry, spec VersionSpec, requested bool) (*versionEntry, bool) {
	for _, e := range entries {
		if requested && !spec.Matches(e.version) {
			continue
		}
		view := viewOf(e.def)
		if !v.s.versionsAllow(view) {
			continue
		}
		if v.usable(ctx, e) {
			return e, true
		}
		if requested {
			return nil, false
		}
	}
	return nil, false
}

// listed returns, for each component of kind, the newest version the
// request in ctx may use, with the versions it may use in
// _meta.fastmcp.versions, newest first.
func listed[T any](ctx context.Context, v *versionedComponents, kind string, withMeta func(T, mcp.Meta) T) []T {
	var out []T
	for _, key := range v.keysOf(kind) {
		var usable []*versionEntry
		for _, e := range v.versionsOf(kind, key) {
			if spec, ok := ctx.Value(templateReadVersion{}).(VersionSpec); ok && kind == "resource template" && !spec.Matches(e.version) {
				continue
			}
			if v.usable(ctx, e) {
				usable = append(usable, e)
			}
		}
		if len(usable) == 0 {
			continue
		}
		versions := make([]string, len(usable))
		for i, e := range usable {
			versions[i] = e.version
		}
		newest, _ := usable[0].def.(T)
		meta := metaOf(usable[0].def)
		out = append(out, withMeta(newest, withNested(maps.Clone(meta), "fastmcp", "versions", slices.Compact(versions))))
	}
	return out
}

// metaOf returns the _meta of a listed component.
func metaOf(def any) mcp.Meta {
	switch c := def.(type) {
	case *mcp.Tool:
		return c.Meta
	case *mcp.Prompt:
		return c.Meta
	case *mcp.Resource:
		return c.Meta
	}
	t, _ := def.(*mcp.ResourceTemplate)
	return t.Meta
}

// ListTools lists the newest usable version of each versioned tool.
func (v *versionedComponents) ListTools(ctx context.Context) ([]*mcp.Tool, error) {
	return listed(ctx, v, "tool", func(t *mcp.Tool, meta mcp.Meta) *mcp.Tool {
		shown := *t
		shown.Meta = meta
		return &shown
	}), nil
}

// ListPrompts lists the newest usable version of each versioned prompt.
func (v *versionedComponents) ListPrompts(ctx context.Context) ([]*mcp.Prompt, error) {
	return listed(ctx, v, "prompt", func(p *mcp.Prompt, meta mcp.Meta) *mcp.Prompt {
		shown := *p
		shown.Meta = meta
		return &shown
	}), nil
}

// ListResources lists the newest usable version of each versioned fixed
// resource.
func (v *versionedComponents) ListResources(ctx context.Context) ([]*mcp.Resource, error) {
	return listed(ctx, v, "resource", func(r *mcp.Resource, meta mcp.Meta) *mcp.Resource {
		shown := *r
		shown.Meta = meta
		return &shown
	}), nil
}

// ListResourceTemplates lists the newest usable version of each versioned
// template.
func (v *versionedComponents) ListResourceTemplates(ctx context.Context) ([]*mcp.ResourceTemplate, error) {
	return listed(ctx, v, "resource template", func(t *mcp.ResourceTemplate, meta mcp.Meta) *mcp.ResourceTemplate {
		shown := *t
		shown.Meta = meta
		return &shown
	}), nil
}

// CallTool calls the version of the tool that the request reaches. A
// name that has versions is answered here even when the caller may use
// none of them, with the error an unknown name gets.
func (v *versionedComponents) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	entries := v.versionsOf("tool", req.Params.Name)
	if len(entries) == 0 {
		return nil, false, nil
	}
	spec, requested := requestedVersion(req.Params.Meta)
	e, ok := v.choose(ctx, entries, spec, requested)
	if !ok {
		return nil, true, unknownComponent("tool", req.Params.Name)
	}
	res, err := e.call(ctx, req)
	if err != nil {
		return nil, true, err
	}
	return res, true, nil
}

// lookupTool finds the version of the tool that the call in ctx reaches,
// so that the routing checks the call against that version's schema.
func (v *versionedComponents) lookupTool(ctx context.Context, name string) (*mcp.Tool, bool) {
	var meta mcp.Meta
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		if call, isCall := state.req.(*mcp.CallToolRequest); isCall && call.Params != nil {
			meta = call.Params.Meta
		}
	} else if sent, isSent := ctx.Value(sentKey{}).(*sentCall); isSent {
		meta = sent.req.Params.Meta
	}
	spec, requested := requestedVersion(meta)
	e, ok := v.choose(ctx, v.versionsOf("tool", name), spec, requested)
	if !ok {
		return nil, false
	}
	tool, _ := e.def.(*mcp.Tool)
	return tool, true
}

// GetPrompt renders the version of the prompt that the request reaches,
// as CallTool calls a tool.
func (v *versionedComponents) GetPrompt(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, bool, error) {
	entries := v.versionsOf("prompt", req.Params.Name)
	if len(entries) == 0 {
		return nil, false, nil
	}
	spec, requested := requestedVersion(req.Params.Meta)
	e, ok := v.choose(ctx, entries, spec, requested)
	if !ok {
		return nil, true, unknownComponent("prompt", req.Params.Name)
	}
	res, err := e.get(ctx, req)
	return res, true, err
}

// reader returns the versions that answer a read of uri: the fixed
// resource's, or else those of the first template, in registration order,
// that matches it.
func (v *versionedComponents) reader(uri string) []*versionEntry {
	if entries := v.versionsOf("resource", uri); len(entries) > 0 {
		return entries
	}
	for _, key := range v.keysOf("resource template") {
		entries := v.versionsOf("resource template", key)
		if len(entries) > 0 && entries[0].matches(uri) {
			return entries
		}
	}
	return nil
}

// ReadResource reads the version of the resource that the request
// reaches, as CallTool calls a tool.
func (v *versionedComponents) ReadResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	entries := v.reader(req.Params.URI)
	if len(entries) == 0 {
		return nil, false, nil
	}
	spec, requested := requestedVersion(req.Params.Meta)
	e, ok := v.choose(ctx, entries, spec, requested)
	if !ok {
		disabled := v.disabledTemplate(ctx, entries, spec, requested)
		if res, served, err := v.s.readTwin(ctx, req, disabled); served {
			return res, true, err
		}
		return nil, true, mcp.ResourceNotFoundError(req.Params.URI)
	}
	res, matched, err := e.read(ctx, req)
	if !matched {
		return nil, true, mcp.ResourceNotFoundError(req.Params.URI)
	}
	return res, true, err
}

// Disabled versions are absent from the provider's list. Identify the
// template a read reached before considering a mounted replacement.
func (v *versionedComponents) disabledTemplate(ctx context.Context, entries []*versionEntry, spec VersionSpec, requested bool) componentView {
	entry, found := first(entries, func(e *versionEntry) bool {
		return e.matches != nil && (!requested || spec.Matches(e.version)) && v.s.versionsAllow(viewOf(e.def))
	})
	if found && v.s.disabled(ctx, entry.def) && !(componentAuth{entry.checks, entry.def}).denies(ctx) {
		return viewOf(entry.def)
	}
	return componentView{}
}

// requireArguments returns get with the check go-sdk makes before it
// renders a prompt in its registry: a missing required argument is
// invalid params, with go-sdk's message.
func requireArguments(prompt *mcp.Prompt, get mcp.PromptHandler) mcp.PromptHandler {
	return func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		for _, arg := range prompt.Arguments {
			if _, ok := req.Params.Arguments[arg.Name]; arg.Required && !ok {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("invalid params: missing required argument %q for prompt %q", arg.Name, prompt.Name)}
			}
		}
		return get(ctx, req)
	}
}

// versionRead returns read, a fixed resource's handler, as a version's
// read, with what go-sdk does to the result of a handler in its registry.
func (s *Server) versionRead(read mcp.ResourceHandler, mimeType string) func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
		res, err := s.finishRead(read(ctx, req))(req.Params.URI, mimeType)
		return res, true, err
	}
}

// templateRead returns a template's route as a version's read, with what
// the routing does to the result of the server's own templates.
func (s *Server) templateRead(route *templateRoute) func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
	return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, bool, error) {
		res, matched, err := route.read(ctx, req)
		if !matched {
			return nil, false, nil
		}
		res, err = s.finishRead(res, err)(req.Params.URI, route.mimeType)
		return res, true, err
	}
}

// finishRead returns a function that applies completeRead to a read's
// result and error.
func (s *Server) finishRead(res *mcp.ReadResourceResult, err error) func(uri, mimeType string) (*mcp.ReadResourceResult, error) {
	return func(uri, mimeType string) (*mcp.ReadResourceResult, error) {
		done, completeErr := s.completeRead(res, err, uri, mimeType)
		typed, _ := done.(*mcp.ReadResourceResult)
		return typed, completeErr
	}
}

// RemoveToolVersion stops serving one version of the tool registered
// under name, and reports whether that version was registered, as Python
// FastMCP's remove_tool(name, version) does. The other versions stay.
// [Server.RemoveTool] removes every version. The other Remove methods
// remove every version too.
func (s *Server) RemoveToolVersion(name, version string) bool {
	if version == "" || !s.versioned.remove("tool", name, version) {
		return false
	}
	if !s.versioned.has("tool", name) {
		s.unlinkApp(name)
	}
	return true
}
