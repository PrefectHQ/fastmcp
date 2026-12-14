package fastmcp

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A transform maps the caller's address back to its registration. Keep the
// address at this server so lookup and execution choose the same version,
// even when a mounted server maps it again.
type aliasKey struct{ server *Server }

func (s *Server) asAlias(ctx context.Context, address string) context.Context {
	return context.WithValue(ctx, aliasKey{s}, address)
}

func (s *Server) alias(ctx context.Context) string {
	name, _ := ctx.Value(aliasKey{s}).(string)
	return name
}

func (v componentView) serves(address string) bool {
	return v.address == address || v.kind == "template" && templateMatches(v.address, address)
}

// A transformed list starts with one definition per source. Only aliases
// that expose a different set of versions need a replacement definition.
// Key replacements by the exact definition returned from listed so the
// normal provider merge decides which source wins.
type aliasCatalogKey struct{ server *Server }

func listedVersion[T any](entries []*versionEntry, withMeta func(T, mcp.Meta) T) T {
	versions := make([]string, len(entries))
	for i, e := range entries {
		versions[i] = e.version
	}
	newest, _ := entries[0].def.(T)
	return withMeta(newest, withNested(maps.Clone(metaOf(entries[0].def)), "fastmcp", "versions", slices.Compact(versions)))
}

func recordAliases[T any](ctx context.Context, s *Server, shown T, entries []*versionEntry, withMeta func(T, mcp.Meta) T) {
	catalog, _ := ctx.Value(aliasCatalogKey{s}).(*sync.Map)
	if catalog == nil || len(entries) < 2 {
		return
	}
	alternates := make(map[string]T)
	for address, versions := range s.aliasVersions(ctx, entries) {
		if len(versions) != len(entries) {
			alternates[address] = listedVersion(versions, withMeta)
		}
	}
	if len(alternates) > 0 {
		catalog.Store(shown, alternates)
	}
}

func (s *Server) aliasVersions(ctx context.Context, entries []*versionEntry) map[string][]*versionEntry {
	rules := s.visibilityRules(ctx)
	allowed := make(map[string][]*versionEntry)
	for _, e := range entries {
		views := s.transformedViews(ctx, e.def)
		for _, v := range views {
			if !rulesHide(rules, v) {
				allowed[v.address] = append(allowed[v.address], e)
			}
		}
	}
	return allowed
}

// A registration can gain an alias in a later version. A lookup for
// that alias must not call an earlier handler just because the transform
// maps both versions back to the same registration.
func (s *Server) servesAlias(ctx context.Context, e *versionEntry, entries []*versionEntry) bool {
	address := s.alias(ctx)
	if address == "" || len(entries) == 1 {
		return true
	}
	matches := func(entry *versionEntry) bool {
		return slices.ContainsFunc(s.transformedViews(ctx, entry.def), func(v componentView) bool { return v.serves(address) })
	}
	return matches(e) || !slices.ContainsFunc(entries, matches)
}

// Each pass presents a full catalog to the transforms, with one version
// per source. Sources that share an alias must compete in the same pass,
// in transform order, so that the first visible definition still wins.
// Keep the original pass for all other names, including synthetic tools.
func projectAliases[T any](ctx context.Context, s *Server, ts []Transform, base []T, key func(T) string, list func(Transform, context.Context, []T) ([]T, error)) ([]T, error) {
	catalog, _ := ctx.Value(aliasCatalogKey{s}).(*sync.Map)
	type choice struct {
		index   int
		version T
	}
	changes := make(map[string][]choice)
	for i, item := range base {
		raw, _ := catalog.Load(item)
		alternates, _ := raw.(map[string]T)
		for address, version := range alternates {
			changes[address] = append(changes[address], choice{i, version})
		}
	}
	if len(changes) == 0 {
		return listThrough(ctx, ts, base, list)
	}
	shown, err := listThrough(ctx, ts, slices.Clone(base), list)
	if err != nil {
		return nil, err
	}
	result := make([]T, 0, len(shown))
	for _, x := range shown {
		if _, changed := changes[key(x)]; !changed {
			result = append(result, x)
		}
	}
	for address, choices := range changes {
		changed := slices.Clone(base)
		for _, candidate := range choices {
			changed[candidate.index] = candidate.version
		}
		projected, err := listThrough(ctx, ts, changed, list)
		if err != nil {
			return nil, err
		}
		for _, x := range projected {
			if key(x) == address {
				result = append(result, x)
			}
		}
	}
	return result, nil
}
