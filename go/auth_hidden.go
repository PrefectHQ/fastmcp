package fastmcp

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/skills"
)

// componentAuth is a component's own checks, and the component as clients
// list it, which the checks see.
type componentAuth struct {
	checks    []AuthCheck
	component any
}

// authorizeComponent records the checks of the component registered
// under kind and key, which the server applies while the key is
// registered. Call it before the SDK has the component, and call what it
// returns after: checks take effect at once, so a component that gets
// them is never shown without them, while removing checks waits until the
// component they guarded is gone.
func (s *Server) authorizeComponent(kind, key string, checks []AuthCheck, component any) func() {
	s.listens.registered(kind, key)
	if t, ok := component.(*mcp.ResourceTemplate); ok && t.URITemplate != key {
		// The checks see the template as clients list it.
		shown := *t
		shown.URITemplate = key
		component = &shown
	}
	if len(checks) == 0 {
		return func() { s.forgetComponentAuth(kind, key) }
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.componentAuth == nil {
		s.componentAuth = map[componentKey]componentAuth{}
	}
	s.componentAuth[componentKey{kind, key}] = componentAuth{slices.Clone(checks), component}
	return func() {}
}

// forgetComponentAuth drops the checks of the components at keys.
func (s *Server) forgetComponentAuth(kind string, keys ...string) {
	s.listens.registered(kind, keys...)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		delete(s.componentAuth, componentKey{kind, key})
	}
}

// hidden reports whether the server's own component at kind and key has
// checks that deny the request in ctx. A key that is no longer registered
// has no checks, so a component that a provider or the SDK serves after
// the server's own was removed is not hidden by the removed one's checks.
func (s *Server) hidden(ctx context.Context, kind, key string) bool {
	k := componentKey{kind, key}
	s.mu.Lock()
	entry, ok := s.componentAuth[k]
	registered := s.registered[k]
	s.mu.Unlock()
	return ok && registered && entry.denies(ctx)
}

// ownChecks returns the checks of the server's own component at kind and
// key, while it is registered.
func (s *Server) ownChecks(kind, key string) []AuthCheck {
	k := componentKey{kind, key}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.registered[k] {
		return nil
	}
	return s.componentAuth[k].checks
}

// hasChecks reports whether any component of kind has checks of its own.
func (s *Server) hasChecks(kind string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.componentAuth {
		if k.kind == kind {
			return true
		}
	}
	return false
}

// denies reports whether the checks deny the request in ctx. Over stdio
// every check passes.
func (a componentAuth) denies(ctx context.Context) bool {
	if overStdio(ctx) {
		return false
	}
	token, _ := AccessToken(ctx)
	allowed, _ := RunAuthChecks(ctx, AuthContext{Token: token, Component: a.component}, a.checks...)
	return !allowed
}

// listKinds maps each list method to the kind of component it lists.
var listKinds = map[string]string{
	"tools/list":               "tool",
	"resources/list":           "resource",
	"resources/templates/list": "resource template",
	"prompts/list":             "prompt",
}

// withoutHidden returns the merged list of method without the server's own
// components that the request in ctx may not see. It filters the merged
// list, not the server's part of it, so a provider's component under the
// same key does not show in place of a hidden one, which a call would not
// reach either. A fixed resource is left out when a read of its URI would
// reach a hidden component, as [Server.readHidden] decides, and so is the
// server's own hidden one even when a template answers its URI instead.
func withoutHidden[T any](ctx context.Context, s *Server, method string, items []T, key func(T) string) []T {
	kind := listKinds[method]
	if kind == "resource" {
		return slices.DeleteFunc(items, func(item T) bool {
			return s.hidden(ctx, kind, key(item)) || s.readHidden(ctx, key(item)) || disabledItem(ctx, s, item)
		})
	}
	return slices.DeleteFunc(items, func(item T) bool { return s.hidden(ctx, kind, key(item)) || disabledItem(ctx, s, item) })
}

// readHidden reports whether the server refuses a read of uri by the
// request in ctx because of a component of its own that the request may
// not see, and no mounted twin may answer for it. See [Server.ownRead].
func (s *Server) readHidden(ctx context.Context, uri string) bool {
	read := s.ownRead(ctx, uri)
	return read.refused && !read.disabledFixed
}

// An ownReader is what answers a read of one URI among the server's own
// components, for one caller.
type ownReader struct {
	// fixed is true when the server's own fixed resource at the URI
	// answers, through the SDK.
	fixed bool
	// routes are the templates the caller may see, in the order they are
	// tried.
	routes []*templateRoute
	// refused is true when a component the caller may not see would
	// answer and none the caller may see matches the URI.
	refused bool
	// disabledFixed is true when the fixed resource at the URI is
	// disabled for the caller and its checks allow the caller, so a
	// mounted twin may answer for it (see readTwin).
	disabledFixed bool
}

// ownRead decides who answers a read of uri for the request in ctx, from
// one snapshot of the server's components and their checks, so a
// component removed while the read runs is never served without its
// checks. A read tries the server's own fixed resource at uri, then its
// templates in order, then the SDK's other resources and the providers.
//
// A component hidden from the caller, or disabled for it (see
// [Server.Disable]), answers as if it were not registered: it is skipped, and the next of the server's own components
// that the caller may see and that matches answers. When none matches but
// a hidden one does, the read is refused as not found and goes no
// further, so no resource added through [Server.MCP], provider, or
// mounted server answers it: a caller cannot read through another
// component a URI that lists leave out. A template matches a URI when its
// pattern does; one that refuses the values once decoded still counts.
func (s *Server) ownRead(ctx context.Context, uri string) ownReader {
	fixedKey := componentKey{"resource", uri}
	s.mu.Lock()
	fixed := s.registered[fixedKey]
	fixedAuth, fixedGuarded := s.componentAuth[fixedKey]
	routes := slices.Clone(s.routes)
	checks := make([]*componentAuth, len(routes))
	for i, r := range routes {
		if entry, ok := s.componentAuth[componentKey{"resource template", r.authored}]; ok {
			checks[i] = &entry
		}
	}
	s.mu.Unlock()
	fixedOff, routeOff := s.ownReadDisabled(ctx, uri, fixed, routes)

	if fixed && !fixedOff && (!fixedGuarded || !fixedAuth.denies(ctx)) {
		return ownReader{fixed: true}
	}
	read := ownReader{disabledFixed: fixed && fixedOff && (!fixedGuarded || !fixedAuth.denies(ctx))}
	claimed := fixed
	for i, r := range routes {
		if !routeOff[i] && (checks[i] == nil || !checks[i].denies(ctx)) {
			read.routes = append(read.routes, r)
			continue
		}
		claimed = claimed || r.matches(uri)
	}
	read.refused = claimed && !slices.ContainsFunc(read.routes, func(r *templateRoute) bool { return r.matches(uri) })
	return read
}

// matches reports whether the route's template matches uri.
func (r *templateRoute) matches(uri string) bool {
	// The template parsed when it was added, so it parses again.
	parsed, _ := parseTemplate(r.authored)
	_, matched := parsed.match(uri)
	return matched
}

// unknownComponent returns the error the server sends for a call, get, or
// completion that names no component it serves, which it also sends for
// one it hides: the SDK's own error for an unknown tool or prompt, and the
// completion error for an unknown reference.
func unknownComponent(kind, name string) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown %s %q", kind, name)}
}

// stdioKey marks the context of a server serving stdio.
type stdioKey struct{}

// withStdio returns ctx marked as serving stdio, where every auth check
// passes.
func withStdio(ctx context.Context) context.Context { return context.WithValue(ctx, stdioKey{}, true) }

// overStdio reports whether ctx is a request that came over stdio.
func overStdio(ctx context.Context) bool { return ctx.Value(stdioKey{}) != nil }

// readableSkills removes from catalog the skills whose files and
// manifest the request in ctx may not all read, and returns it. Python
// FastMCP advertises a skill only when the caller can read every file it
// lists, and the methods that answer from the catalog, skills/list,
// skills/get, and resources/directory/read, then answer as if a hidden
// skill were not served.
func (s *Server) readableSkills(ctx context.Context, catalog map[string]*skills.Skill) map[string]*skills.Skill {
	mayRead := s.readCheck(ctx, s.catalogProviders(ctx))
	maps.DeleteFunc(catalog, func(path string, skill *skills.Skill) bool {
		if !mayRead(skills.FileURI(path, skills.ManifestFile)) {
			return true
		}
		for file := range skill.Files() {
			if !mayRead(skills.FileURI(path, file)) {
				return true
			}
		}
		return false
	})
	return catalog
}

// readCheck returns the checks a skill file or resource update must
// pass for the caller in ctx.
func (s *Server) readCheck(ctx context.Context, providers []Provider) func(string) bool {
	var req mcp.ReadResourceRequest
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		req.Session, _ = state.req.GetSession().(*mcp.ServerSession)
		req.Extra = state.req.GetExtra()
	}
	// A resource can still be available under another alias. Skills and
	// subscriptions must check the URI they actually publish.
	hidden := s.servedResourceCheck(ctx, s.currentTransforms(), &req, s.sdk, providers)
	return func(uri string) bool {
		if s.readHidden(ctx, uri) || s.versioned.readRefused(ctx, uri) || s.readDisabled(ctx, uri, providers) || hidden(uri) {
			return false
		}
		read := req
		read.Params = &mcp.ReadResourceParams{URI: uri}
		return s.checkResourceAccess(ctx, &read) == nil
	}
}
