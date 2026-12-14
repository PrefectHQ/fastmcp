package fastmcp

import (
	"context"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A direct mount keeps the child's addresses. The parent's aliases can
// therefore narrow version selection inside the child, while the child
// still runs its own checks, middleware and handlers. A mount that maps
// addresses needs a translation before it can use this path.
type mountSelectionKey struct{ child *Server }

type mountSelection struct {
	req    mcp.Request
	spec   VersionSpec
	pinned bool
	accept func(*versionEntry, []*versionEntry) bool
}

func (m *mountedServer) selectAlias(ctx context.Context, req mcp.Request) context.Context {
	if m.parent == nil || m.parent.alias(ctx) == "" || len(m.parent.currentTransforms()) == 0 || len(m.child.currentTransforms()) != 0 {
		return ctx
	}
	selection := &mountSelection{req: req}
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok && state.req.GetParams() != nil {
		selection.spec, selection.pinned = requestedVersion(state.req.GetParams().GetMeta())
	}
	selection.accept = func(e *versionEntry, entries []*versionEntry) bool {
		return !m.parent.disabled(ctx, e.def) && m.parent.servesAlias(ctx, e, entries)
	}
	return context.WithValue(m.child.asAlias(ctx, m.parent.alias(ctx)), mountSelectionKey{m.child}, selection)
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

// Ask the child through its list middleware for each alias's actual
// definition. Version metadata alone cannot recover an older schema.
func mountedAliasesFor[T any](ctx context.Context, m *mountedServer, items []T, list func(context.Context) ([]T, error)) ([]T, error) {
	if m.parent == nil || m.parent.alias(ctx) != "" || len(m.child.currentTransforms()) != 0 {
		return items, nil
	}
	catalog, _ := ctx.Value(aliasCatalogKey{m.parent}).(*sync.Map)
	if catalog == nil {
		return items, nil
	}
	for _, item := range items {
		versions := componentStrings(metaOf(item), "versions")
		if len(versions) < 2 {
			continue
		}
		source := viewOf(item)
		kind := source.kind
		if kind == "template" {
			kind = "resource template"
		}
		entries := m.child.versioned.versionsOf(kind, source.address)
		available := make(map[string]bool, len(versions))
		for _, version := range versions {
			available[version] = true
		}
		listed := slices.DeleteFunc(slices.Clone(entries), func(e *versionEntry) bool { return !available[e.version] })
		alternates := make(map[string]T)
		for alias, visible := range m.parent.aliasVersions(ctx, listed) {
			if len(visible) == len(listed) {
				continue
			}
			projected, err := list(m.parent.asAlias(ctx, alias))
			if err != nil {
				return nil, err
			}
			if candidate, ok := first(projected, func(x T) bool { return viewOf(any(x)).address == source.address }); ok {
				alternates[alias] = candidate
			}
		}
		catalog.Store(item, alternates)
	}
	return items, nil
}
