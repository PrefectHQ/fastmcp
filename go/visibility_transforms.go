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
// One form is the component's. None, as a search transform lists, leaves
// the component under its own name, which is how Python's search transform
// passes a call through. Several forms are ambiguous: the component is
// judged under its own name and every form, and any rule that hides one
// hides it. When a transform fails or panics, no form is known, and
// transformedViews returns false, so that the component is disabled.
func (s *Server) transformedViews(ctx context.Context, item any) ([]componentView, bool) {
	own := viewOf(item)
	ts := s.currentTransforms()
	if len(ts) == 0 {
		return []componentView{own}, true
	}
	var forms []componentView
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
	switch {
	case !ok:
		return nil, false
	case len(forms) == 1:
		return forms, true
	case len(forms) == 0:
		return []componentView{own}, true
	}
	return append([]componentView{own}, forms...), true
}

// formsThrough returns what ts list for item that they do not list for an
// empty list, and false when a transform fails or panics.
func formsThrough[T any](ctx context.Context, ts []Transform, item T,
	list func(Transform, context.Context, []T) ([]T, error),
) ([]componentView, bool) {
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
	var forms []componentView
	for _, l := range listed {
		if v := viewOf(any(l)); !added[viewKey(v)] {
			forms = append(forms, v)
		}
	}
	return forms, true
}

// viewKey returns the component's key, as [ComponentKey] writes it.
func viewKey(v componentView) string {
	return ComponentKey(v.kind, v.address, v.version)
}
