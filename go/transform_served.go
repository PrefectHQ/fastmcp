package fastmcp

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The routing below the server's transforms judges each component it
// finds by its transformed form (see transformedViews), which it works
// out from that component alone. A get or read also checks the form the
// transforms serve in the full list, as callTransformed checks the tool
// that GetTool serves, so that neither check is the only one. A transform
// that fails or panics on the full list hides what is asked for.

// servedPromptHidden reports whether the visibility rules hide the prompt
// that req gets, as ts list it among the server's prompts, or by its name
// alone when they do not list it.
func (s *Server) servedPromptHidden(ctx context.Context, ts []Transform, req *mcp.GetPromptRequest, next mcp.MethodHandler) bool {
	if len(s.visibilityRules(ctx)) == 0 {
		return false
	}
	res, _ := promptLister.list(ctx, s, &mcp.ListPromptsRequest{Session: req.Session, Extra: req.Extra, Params: &mcp.ListPromptsParams{}}, next)
	served, err := listSafely(ctx, ts, listedItems(promptLister, res), Transform.ListPrompts)
	if err != nil {
		return true
	}
	prompt, found := first(served, func(p *mcp.Prompt) bool { return p.Name == req.Params.Name })
	if !found {
		prompt = &mcp.Prompt{Name: req.Params.Name}
	}
	return s.hiddenAsServed(ctx, prompt)
}

// servedResourceHidden reports whether the visibility rules hide what req
// reads, as ts list it among the server's resources, or else the first
// template they list that matches its URI, or else the URI alone.
func (s *Server) servedResourceHidden(ctx context.Context, ts []Transform, req *mcp.ReadResourceRequest, next mcp.MethodHandler) bool {
	if len(s.visibilityRules(ctx)) == 0 {
		return false
	}
	uri := req.Params.URI
	res, _ := resourceLister.list(ctx, s, &mcp.ListResourcesRequest{Session: req.Session, Extra: req.Extra, Params: &mcp.ListResourcesParams{}}, next)
	resources, err := listSafely(ctx, ts, listedItems(resourceLister, res), Transform.ListResources)
	if err != nil {
		return true
	}
	if r, found := first(resources, func(r *mcp.Resource) bool { return r.URI == uri }); found {
		return s.hiddenAsServed(ctx, r)
	}
	res, _ = templateLister.list(ctx, s, &mcp.ListResourceTemplatesRequest{Session: req.Session, Extra: req.Extra, Params: &mcp.ListResourceTemplatesParams{}}, s.advertiseTemplates(next))
	templates, err := listSafely(ctx, ts, listedItems(templateLister, res), Transform.ListResourceTemplates)
	if err != nil {
		return true
	}
	if t, found := first(templates, func(t *mcp.ResourceTemplate) bool { return templateMatches(t.URITemplate, uri) }); found {
		return s.hiddenAsServed(ctx, t)
	}
	return s.hiddenAsServed(ctx, &mcp.Resource{URI: uri})
}

// listedItems returns the items of res, a list result of l's method, or
// none when res is not one, as when the list failed. The SDK's list fails
// only for a bad cursor, which the lists the routing makes do not send.
func listedItems[P mcp.Params, R mcp.Result, T any](l lister[P, R, T], res mcp.Result) []T {
	typed, ok := res.(R)
	if !ok {
		return nil
	}
	return *l.items(typed)
}

// errTransformPanicked is what listSafely returns for a transform that
// panicked.
var errTransformPanicked = errors.New("fastmcp: a transform panicked while listing")

// listSafely passes items through ts, as listThrough does, and returns an
// error when a transform panics.
func listSafely[T any](ctx context.Context, ts []Transform, items []T,
	list func(Transform, context.Context, []T) ([]T, error),
) (out []T, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, errTransformPanicked
		}
	}()
	return listThrough(ctx, ts, items, list)
}
