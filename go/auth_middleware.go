package fastmcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AuthMiddleware applies checks to every component of a server, as
// Python FastMCP's AuthMiddleware does: the lists leave out what the
// checks deny, and a call, read, get, or completion of a denied component
// is refused. Component checks from [Authorize] apply as well; a request
// must pass both.
//
// A refusal is an [*AuthorizationError] whose message the client sees,
// even on a server built with [WithMaskErrorDetails]: a tool error on
// tools/call, and a JSON-RPC error on resources/read and prompts/get. A
// name or URI the server does not serve, or hides from the caller, is
// refused as "not found or not authorized", and so is a denial that does
// not come from scopes alone, so the refusal does not tell the caller that
// a component it may not see exists. When the token lacks scopes and every
// other check allowed, the refusal is an [*InsufficientScopeError] that
// names the scopes the token lacks, those of this middleware and of the
// AuthMiddleware after it in the chain up to the first that has an opaque
// check, so one re-authorization covers them. That refusal does tell the
// caller the component exists, which is what lets it ask for the scopes.
//
// A completion of a denied prompt or template is refused as one the
// server does not serve. Skills whose files the caller may not read are
// left out of skills/list, skills/get, and resources/directory/read, and
// a subscriber that may not read a resource is not told it changed. A
// call checks the tool it reaches, which may be one a [ToolInjector]
// serves; such middleware checks its tools with [CheckToolAccess].
//
// Over stdio every check passes, because the spec gives stdio no bearer
// token and the process at the other end is local.
type AuthMiddleware struct {
	BaseMiddleware
	checks []AuthCheck
}

// NewAuthMiddleware returns middleware that applies checks, all of which
// must allow, to every component. Add it with [WithMiddleware].
func NewAuthMiddleware(checks ...AuthCheck) *AuthMiddleware {
	return &AuthMiddleware{checks: slices.Clone(checks)}
}

// allows reports whether the lists show component to the request in ctx.
func (m *AuthMiddleware) allows(ctx context.Context, component any) bool {
	if overStdio(ctx) {
		return true
	}
	token, _ := AccessToken(ctx)
	ok, _ := RunAuthChecks(ctx, AuthContext{Token: token, Component: component}, m.checks...)
	return ok
}

// allowed returns the items of a list that the request in ctx may see, in
// a new slice, because the list next returned may be shared.
func allowed[T any](ctx context.Context, m *AuthMiddleware, items []T) []T {
	out := make([]T, 0, len(items))
	for _, item := range items {
		if m.allows(ctx, item) {
			out = append(out, item)
		}
	}
	return out
}

// OnListTools leaves out the tools the checks deny.
func (m *AuthMiddleware) OnListTools(ctx context.Context, req *mcp.ListToolsRequest, next CallNext[*mcp.ListToolsRequest, *mcp.ListToolsResult]) (*mcp.ListToolsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	out := *res
	out.Tools = allowed(ctx, m, res.Tools)
	return &out, nil
}

// OnListResources leaves out the resources the checks deny.
func (m *AuthMiddleware) OnListResources(ctx context.Context, req *mcp.ListResourcesRequest, next CallNext[*mcp.ListResourcesRequest, *mcp.ListResourcesResult]) (*mcp.ListResourcesResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	out := *res
	out.Resources = allowed(ctx, m, res.Resources)
	return &out, nil
}

// OnListResourceTemplates leaves out the templates the checks deny.
func (m *AuthMiddleware) OnListResourceTemplates(ctx context.Context, req *mcp.ListResourceTemplatesRequest, next CallNext[*mcp.ListResourceTemplatesRequest, *mcp.ListResourceTemplatesResult]) (*mcp.ListResourceTemplatesResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	out := *res
	out.ResourceTemplates = allowed(ctx, m, res.ResourceTemplates)
	return &out, nil
}

// OnListPrompts leaves out the prompts the checks deny.
func (m *AuthMiddleware) OnListPrompts(ctx context.Context, req *mcp.ListPromptsRequest, next CallNext[*mcp.ListPromptsRequest, *mcp.ListPromptsResult]) (*mcp.ListPromptsResult, error) {
	res, err := next(ctx, req)
	if err != nil {
		return nil, err
	}
	out := *res
	out.Prompts = allowed(ctx, m, res.Prompts)
	return &out, nil
}

// OnCallTool refuses a call of a tool the checks deny.
func (m *AuthMiddleware) OnCallTool(ctx context.Context, req *mcp.CallToolRequest, next CallNext[*mcp.CallToolRequest, mcp.Result]) (mcp.Result, error) {
	if overStdio(ctx) {
		return next(ctx, req)
	}
	name := req.Params.Name
	tool, found := resolveTool(ctx, name)
	if err := m.authorize(ctx, "tool", name, found, tool); err != nil {
		return nil, err
	}
	return next(ctx, req)
}

// OnGetPrompt refuses a get of a prompt the checks deny.
func (m *AuthMiddleware) OnGetPrompt(ctx context.Context, req *mcp.GetPromptRequest, next CallNext[*mcp.GetPromptRequest, *mcp.GetPromptResult]) (*mcp.GetPromptResult, error) {
	if overStdio(ctx) {
		return next(ctx, req)
	}
	name := req.Params.Name
	prompt, found := LookupPrompt(ctx, name)
	if err := m.authorize(ctx, "prompt", name, found, prompt); err != nil {
		return nil, err
	}
	return next(ctx, req)
}

// CheckResourceAccess refuses a read the checks deny. The server runs it
// before every read and wherever it must know whether a read would be
// allowed, such as for the files of a skill.
//
// Which component answers a read is known only once the read runs: the
// server's own fixed resource at the URI, else the first of the templates
// that match it and accept its values, else a fixed resource or template
// of the SDK or a provider. So unless the server's own fixed resource
// answers, every component that could answer, the fixed resource listed at
// the URI and each template that matches it, must pass the checks.
func (m *AuthMiddleware) CheckResourceAccess(ctx context.Context, req *mcp.ReadResourceRequest) error {
	if overStdio(ctx) {
		return nil
	}
	uri := req.Params.URI
	candidates := readCandidates(ctx, uri)
	if len(candidates) == 0 {
		return m.authorize(ctx, "resource", uri, false, nil)
	}
	for _, c := range candidates {
		if err := m.authorize(ctx, "resource", uri, true, c); err != nil {
			return err
		}
	}
	return nil
}

// readCandidates returns the components that could answer a read of uri,
// as the server whose chain ctx is in lists them: its own fixed resource
// alone when it has one, and otherwise the fixed resource listed at uri
// and every listed template that matches it or does not parse. It returns
// none when the templates cannot be listed, so a read the checks cannot
// cover is refused.
func readCandidates(ctx context.Context, uri string) []any {
	resource, found := LookupResource(ctx, uri)
	state, _ := ctx.Value(chainKey{}).(*chainState)
	if found && state.server.ownsResource(uri) {
		return []any{resource}
	}
	var candidates []any
	if found {
		candidates = append(candidates, resource)
	}
	list, _, ok := lookupList[*mcp.ListResourceTemplatesResult](ctx, "resources/templates/list",
		func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
			return &mcp.ListResourceTemplatesRequest{Session: s, Extra: e, Params: &mcp.ListResourceTemplatesParams{}}
		})
	if !ok {
		return nil
	}
	for _, t := range list.ResourceTemplates {
		// A provider may answer reads through a template this package
		// cannot parse, so such a template is a candidate for every URI.
		parsed, err := parseTemplate(t.URITemplate)
		if err != nil {
			candidates = append(candidates, t)
			continue
		}
		if _, matched := parsed.match(uri); matched {
			candidates = append(candidates, t)
		}
	}
	return candidates
}

// ownsResource reports whether the server registered a fixed resource at
// uri itself, which a read of uri always reaches first.
func (s *Server) ownsResource(uri string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registered[componentKey{"resource", uri}]
}

// OnComplete refuses a completion of a prompt or template the checks
// deny with the error the server sends for one it does not serve, so a
// completion tells the caller no more than the lists do. It refuses one
// it cannot find the same way, which the server would refuse anyway.
func (m *AuthMiddleware) OnComplete(ctx context.Context, req *mcp.CompleteRequest, next CallNext[*mcp.CompleteRequest, *mcp.CompleteResult]) (*mcp.CompleteResult, error) {
	if overStdio(ctx) {
		return next(ctx, req)
	}
	ref := req.Params.Ref
	kind, name := "prompt", ref.Name
	var component any
	var found bool
	if ref.Type == "ref/resource" {
		kind, name = "resource template", ref.URI
		component, found = templateNamed(ctx, ref.URI)
	} else {
		component, found = LookupPrompt(ctx, ref.Name)
	}
	if !found || !m.allows(ctx, component) {
		return nil, unknownComponent(kind, name)
	}
	return next(ctx, req)
}

// templateNamed returns the listed template whose form is uriTemplate,
// which is how a completion names one.
func templateNamed(ctx context.Context, uriTemplate string) (*mcp.ResourceTemplate, bool) {
	list, _, ok := lookupList[*mcp.ListResourceTemplatesResult](ctx, "resources/templates/list",
		func(s *mcp.ServerSession, e *mcp.RequestExtra) mcp.Request {
			return &mcp.ListResourceTemplatesRequest{Session: s, Extra: e, Params: &mcp.ListResourceTemplatesParams{}}
		})
	if !ok {
		return nil, false
	}
	return first(list.ResourceTemplates, func(t *mcp.ResourceTemplate) bool { return t.URITemplate == uriTemplate })
}

// authorize returns nil when the checks allow the request in ctx to use
// component, which found says the lookup of kind and name found, and the
// refusal the client sees when they do not. The refusal wraps an [*Error],
// so it is shown even when the server masks errors.
func (m *AuthMiddleware) authorize(ctx context.Context, kind, name string, found bool, component any) error {
	unseen := &AuthorizationError{Message: fmt.Sprintf("Authorization failed for %s '%s': not found or not authorized", kind, name)}
	if !found {
		return &Error{err: unseen}
	}
	token, _ := AccessToken(ctx)
	a := AuthContext{Token: token, Component: component}
	ok, missing, err := runWithShortfall(ctx, a, m.checks)
	switch {
	case err != nil:
		return &Error{err: err}
	case ok:
		return nil
	case len(missing) > 0:
		missing = m.chainShortfall(ctx, a, missing)
		return &Error{err: &InsufficientScopeError{
			RequiredScopes: missing,
			Message: fmt.Sprintf("Authorization failed for %s '%s': insufficient scope (required: %s)",
				kind, name, strings.Join(missing, ", ")),
		}}
	}
	return &Error{err: unseen}
}

// chainShortfall widens own, the scopes this middleware found missing, to
// the scopes the AuthMiddleware after it in the chain would find missing,
// so a caller that gets them all in one re-authorization is not refused
// again by the next layer. Python FastMCP's _chain_shortfall.
//
// It reads their requirements without running their checks. It stops at
// the first whose checks are not all scope checks: whether that layer
// would allow the caller is unknown, so nothing at or after it may be
// named. Middleware before this one has already allowed the request.
func (m *AuthMiddleware) chainShortfall(ctx context.Context, a AuthContext, own []string) []string {
	// authorize names scopes only for a component a lookup found, and a
	// lookup finds one only inside a chain, so ctx has the chain state.
	state, _ := ctx.Value(chainKey{}).(*chainState)
	chain := state.server.middlewareList()
	at := slices.Index(chain, Middleware(m))
	if at < 0 {
		return own
	}
	missing := slices.Clone(own)
	for _, layer := range chain[at+1:] {
		sibling, ok := layer.(*AuthMiddleware)
		if !ok {
			continue
		}
		scopes, known := scopeRequirements(a, sibling.checks)
		if !known {
			break
		}
		missing = append(missing, scopes...)
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}
