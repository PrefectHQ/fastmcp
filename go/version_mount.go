package fastmcp

import (
	"context"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The child chooses a version before the caller's transforms run. Pass
// the parent's selection down with the request so that each version can
// be checked under the name the caller used at every mount.
type mountSelectionKey struct{ child *Server }

type mountSelection struct {
	req    mcp.Request
	spec   VersionSpec
	pinned bool
	accept func(*versionEntry, []*versionEntry) bool
}

func (m *mountedServer) selectAlias(ctx context.Context, req mcp.Request) context.Context {
	if m.parent == nil {
		return ctx
	}
	inherited := ctx.Value(mountSelectionKey{m.parent}) != nil
	local := m.parent.alias(ctx) != "" && (len(m.parent.currentTransforms()) != 0 || m.parent.filtersComponents(ctx))
	if !inherited && !local {
		return ctx
	}
	selection := &mountSelection{req: req}
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok && state.req.GetParams() != nil {
		selection.spec, selection.pinned = requestedVersion(state.req.GetParams().GetMeta())
	}
	selection.accept = func(e *versionEntry, entries []*versionEntry) bool {
		return m.acceptsVersion(ctx, e, entries)
	}
	return context.WithValue(ctx, mountSelectionKey{m.child}, selection)
}

func (m *mountedServer) acceptsVersion(ctx context.Context, e *versionEntry, entries []*versionEntry) bool {
	ts := slices.Concat(m.child.currentTransforms(), m.options.transforms)
	if len(ts) == 0 && m.options.namespace == "" && len(m.options.toolNames) == 0 {
		return !m.parent.disabled(ctx, e.def) && m.parent.servesAlias(ctx, e, entries) && m.parent.mountAllows(ctx, e, entries)
	}
	var mapped []*versionEntry
	for _, entry := range entries {
		for _, form := range transformedForms(ctx, ts, entry.def) {
			mapped = append(mapped, &versionEntry{version: entry.version, def: m.options.address(form)})
		}
	}
	return slices.ContainsFunc(mapped, func(candidate *versionEntry) bool {
		return candidate.version == e.version && !m.parent.disabled(ctx, candidate.def) &&
			m.parent.servesAlias(ctx, candidate, mapped) && m.parent.mountAllows(ctx, candidate, mapped)
	})
}

// address applies the name changes that follow the provider transforms.
func (c providerConfig) address(item any) any {
	switch x := item.(type) {
	case *mcp.Tool:
		t := *x
		if name, ok := c.toolNames[t.Name]; ok {
			t.Name = name
		}
		if c.namespace != "" {
			t.Name = c.namespace.Name(t.Name)
		}
		return &t
	case *mcp.Prompt:
		p := *x
		if c.namespace != "" {
			p.Name = c.namespace.Name(p.Name)
		}
		return &p
	case *mcp.Resource:
		r := *x
		if c.namespace != "" {
			r.URI = c.namespace.URI(r.URI)
		}
		return &r
	}
	x, _ := item.(*mcp.ResourceTemplate)
	t := *x
	if c.namespace != "" {
		t.URITemplate = c.namespace.URI(t.URITemplate)
	}
	return &t
}

// The selection belongs to one mounted request. A call made inside its
// handler starts its own version resolution.
func (s *Server) mountAllows(ctx context.Context, e *versionEntry, entries []*versionEntry) bool {
	selection, _ := ctx.Value(mountSelectionKey{s}).(*mountSelection)
	if selection == nil {
		return true
	}
	if state, ok := ctx.Value(chainKey{}).(*chainState); selection.req != nil && ok && selection.req != state.req {
		return true
	}
	return (!selection.pinned || selection.spec.Matches(e.version)) && selection.accept(e, entries)
}

// Ask the wrapped provider through its list middleware for each alias's
// actual definition. Version metadata alone cannot recover an older
// schema. Record the definition after mount options have renamed it.
func mountedAliasesFor[T any](ctx context.Context, parent *Server, p Provider, list func(context.Context, Provider) ([]T, error)) ([]T, error) {
	items, err := list(ctx, p)
	if err != nil || len(servedServers(p)) == 0 || parent.alias(ctx) != "" {
		return items, err
	}
	catalog, _ := ctx.Value(aliasCatalogKey{parent}).(*sync.Map)
	if catalog == nil && !parent.filtersComponents(ctx) {
		return items, nil
	}
	items = slices.Clone(items)
	for i, item := range items {
		versions := componentStrings(metaOf(item), "versions")
		if len(versions) < 2 {
			continue
		}
		source := viewOf(item)
		alternates := make(map[string]T)
		// The provider merge drops a definition hidden under every
		// alias. Give it a visible version before projecting the aliases.
		replace := catalog == nil || parent.disabled(ctx, item)
		for _, alias := range parent.mountedAliases(ctx, p, item, versions) {
			projected, err := list(parent.asAlias(ctx, alias), p)
			if err != nil {
				return nil, err
			}
			if candidate, ok := first(projected, func(x T) bool { return viewOf(x).address == source.address }); ok {
				if replace {
					items[i] = candidate
					replace = false
				}
				alternates[alias] = candidate
			}
		}
		if catalog != nil {
			catalog.Store(items[i], alternates)
		}
	}
	return items, nil
}

// For a direct registration the definitions are available by name, so
// skip the extra list when an alias exposes every listed version.
func (s *Server) mountedAliases(ctx context.Context, p Provider, item any, versions []string) []string {
	var aliases []string
	if m, ok := p.(*mountedServer); ok && len(m.child.currentTransforms()) == 0 {
		source := viewOf(item)
		kind := source.kind
		if kind == "template" {
			kind = "resource template"
		}
		entries := m.child.versioned.versionsOf(kind, source.address)
		if len(entries) != 0 {
			available := make(map[string]bool, len(versions))
			for _, version := range versions {
				available[version] = true
			}
			listed := slices.DeleteFunc(slices.Clone(entries), func(e *versionEntry) bool { return !available[e.version] })
			for alias, visible := range s.aliasVersions(ctx, listed) {
				if len(visible) != len(listed) {
					aliases = append(aliases, alias)
				}
			}
			return aliases
		}
	}
	for _, v := range s.transformedViews(ctx, item) {
		aliases = append(aliases, v.address)
	}
	return aliases
}
