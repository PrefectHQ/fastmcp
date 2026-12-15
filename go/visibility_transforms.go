package fastmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// transformedViews returns the forms in which the server's transforms
// serve item, a component below them, for the visibility rules to judge,
// so that a renamed component is enabled or disabled under its new name
// and key wherever the routing finds it, as Python FastMCP filters enabled
// components after all transforms. A transform has no lookup from a
// component to its transformed form, so each component goes through the
// transforms' list method alone, and its forms are what they list for it
// beyond what they list for an empty list, such as a search transform's
// own tools.
//
// A transform can list several aliases. The original name counts only
// if it appears in the list or the transform lists no forms at all, as
// when a search transform passes calls through. A failure or panic leaves
// no forms, so the server disables the component.
func (s *Server) transformedViews(ctx context.Context, item any) []componentView {
	forms := transformedForms(ctx, s.currentTransforms(), item)
	views := make([]componentView, len(forms))
	for i, form := range forms {
		views[i] = viewOf(form)
	}
	return views
}

func transformedForms(ctx context.Context, ts []Transform, item any) []any {
	if len(ts) == 0 {
		return []any{item}
	}
	var forms []any
	var ok bool
	switch c := item.(type) {
	case *mcp.Tool:
		forms, ok = formsThrough(ctx, ts, c, Transform.ListTools)
	case *mcp.Prompt:
		forms, ok = formsThrough(ctx, ts, c, Transform.ListPrompts)
	case *mcp.Resource:
		forms, ok = formsThrough(ctx, ts, c, Transform.ListResources)
	default:
		t, _ := item.(*mcp.ResourceTemplate)
		forms, ok = formsThrough(ctx, ts, t, Transform.ListResourceTemplates)
	}
	if ok && len(forms) == 0 {
		return []any{item}
	}
	return forms
}

// formsThrough returns what ts list for item that they do not list for an
// empty list, and false when a transform fails or panics.
func formsThrough[T any](ctx context.Context, ts []Transform, item T,
	list func(Transform, context.Context, []T) ([]T, error),
) ([]any, bool) {
	empty, err := listSafely(ctx, ts, nil, list)
	if err != nil {
		return nil, false
	}
	listed, err := listSafely(ctx, ts, []T{item}, list)
	if err != nil {
		return nil, false
	}
	added := make(map[string]bool, len(empty))
	for _, e := range empty {
		added[viewKey(viewOf(any(e)))] = true
	}
	var forms []any
	for _, l := range listed {
		if v := viewOf(any(l)); !added[viewKey(v)] {
			forms = append(forms, l)
		}
	}
	return forms, true
}

// viewKey returns the component's key, as [ComponentKey] writes it.
func viewKey(v componentView) string {
	return ComponentKey(v.kind, v.address, v.version)
}
