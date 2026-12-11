package fastmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/prefectlabs/fastmcp-go/internal/responsecache"
)

// An AuthContext is what an [AuthCheck] decides on: the caller's token and
// the component the caller wants to see or use. It is Python FastMCP's
// AuthContext.
type AuthContext struct {
	// Token is the request's verified bearer token, or nil when it has
	// none: in memory, and on a server without [Auth].
	Token *VerifiedToken
	// Component is the tool, resource, resource template, or prompt as
	// clients list it: an [*mcp.Tool], [*mcp.Resource],
	// [*mcp.ResourceTemplate], or [*mcp.Prompt]. A check must not change
	// it.
	Component any
}

// Tags returns the component's tags, which [Tags] set and clients see in
// _meta.fastmcp.tags.
func (a AuthContext) Tags() []string {
	c, ok := a.Component.(interface{ GetMeta() map[string]any })
	if !ok {
		return nil
	}
	return ComponentTags(c.GetMeta())
}

// An AuthCheck decides whether a caller may see and use a component. It is
// Python FastMCP's AuthCheck. Allow returns true to allow and false to
// deny. An error that wraps an [*AuthorizationError] denies with that
// error's message, which [AuthMiddleware] sends to the client; any other
// error, or a panic, is a bug in the check, which the server logs and
// treats as a denial, so a broken check fails closed.
//
// [RequireScopes], [RequireRoles], and [RestrictTag] are the built-in
// checks; [AuthCheckFunc] makes one from a function.
type AuthCheck interface {
	Allow(ctx context.Context, a AuthContext) (bool, error)
}

// AuthCheckFunc is an [AuthCheck] written as a function.
type AuthCheckFunc func(ctx context.Context, a AuthContext) (bool, error)

// Allow calls f.
func (f AuthCheckFunc) Allow(ctx context.Context, a AuthContext) (bool, error) { return f(ctx, a) }

// scopeCheck is a check that can name the scopes a token lacks, so that a
// denial it causes can be reported as a scope shortfall the caller can fix
// by asking for those scopes. Other checks are opaque: their denials name
// nothing.
type scopeCheck interface {
	AuthCheck
	// missingScopes returns the scopes the check requires that the token
	// lacks. It is empty without a token, because a missing token is an
	// authentication problem, not a scope shortfall (RFC 6750 section
	// 3.1).
	missingScopes(a AuthContext) []string
}

// RequireScopes returns a check that allows a token holding every one of
// scopes, and denies a request without a token. It is Python FastMCP's
// require_scopes.
func RequireScopes(scopes ...string) AuthCheck {
	return requireScopes{slices.Clone(scopes)}
}

type requireScopes struct{ scopes []string }

func (r requireScopes) Allow(_ context.Context, a AuthContext) (bool, error) {
	return a.Token != nil && len(r.missingScopes(a)) == 0, nil
}

func (r requireScopes) missingScopes(a AuthContext) []string { return lacking(a.Token, r.scopes) }

// lacking returns the scopes of required that token does not hold, and
// none without a token.
func lacking(token *VerifiedToken, required []string) []string {
	if token == nil {
		return nil
	}
	var missing []string
	for _, scope := range required {
		if !slices.Contains(token.Scopes, scope) {
			missing = append(missing, scope)
		}
	}
	return missing
}

// RestrictTag returns a check that allows every component without tag,
// and a component with it only for a token holding every one of scopes.
// It is Python FastMCP's restrict_tag.
func RestrictTag(tag string, scopes ...string) AuthCheck {
	return restrictTag{tag, slices.Clone(scopes)}
}

type restrictTag struct {
	tag    string
	scopes []string
}

func (r restrictTag) Allow(_ context.Context, a AuthContext) (bool, error) {
	if !slices.Contains(a.Tags(), r.tag) {
		return true, nil
	}
	return a.Token != nil && len(lacking(a.Token, r.scopes)) == 0, nil
}

func (r restrictTag) missingScopes(a AuthContext) []string {
	if !slices.Contains(a.Tags(), r.tag) {
		return nil
	}
	return lacking(a.Token, r.scopes)
}

// RequireRoles returns a check that allows a token holding every one of
// roles. It is Python FastMCP's require_roles.
//
// Roles are not part of OAuth or OIDC, so each identity provider puts them
// in a different claim: realm_access.roles on Keycloak, roles on Microsoft
// Entra, cognito:groups on AWS Cognito. extract reads them from the
// token's claims and returns a string (one role), a []string, or a []any
// of strings. It may index and assert without guarding: when it panics,
// or returns anything else, the token holds no roles, and the check
// denies. A request without a token is denied.
//
// A role denial is opaque: OAuth cannot request a role, so the denial
// names no scope, and it keeps [AuthMiddleware] from naming the scopes of
// the checks beside it.
//
// RequireRoles panics when roles is empty, because such a check would
// allow every authenticated caller, which is more likely a mistake than
// the intent.
func RequireRoles(extract func(claims map[string]any) any, roles ...string) AuthCheck {
	if len(roles) == 0 {
		panic("fastmcp: RequireRoles needs at least one role; a check with no roles would allow any authenticated caller")
	}
	return requireRoles{extract, slices.Clone(roles)}
}

type requireRoles struct {
	extract func(map[string]any) any
	roles   []string
}

func (r requireRoles) Allow(_ context.Context, a AuthContext) (bool, error) {
	if a.Token == nil {
		return false, nil
	}
	held := r.held(a.Token.Claims)
	for _, role := range r.roles {
		if !slices.Contains(held, role) {
			return false, nil
		}
	}
	return true, nil
}

// held returns the roles extract reads from claims. A provider that keeps
// one role as a string means that role, not the characters in it.
func (r requireRoles) held(claims map[string]any) (roles []string) {
	defer func() {
		// A token without the claim makes an unguarded extract panic,
		// which is an ordinary denial.
		if recover() != nil {
			roles = nil
		}
	}()
	switch v := r.extract(claims).(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				roles = append(roles, s)
			}
		}
	}
	return roles
}

// An AuthorizationError denies a request with a message for the caller.
// An [AuthCheck] returns one to say why it denies; [AuthMiddleware] sends
// its message to the client, even on a server built with
// [WithMaskErrorDetails]. It is Python FastMCP's AuthorizationError.
type AuthorizationError struct {
	Message string
}

// Error returns Message.
func (e *AuthorizationError) Error() string { return e.Message }

// An InsufficientScopeError is the denial [AuthMiddleware] sends when the
// caller's token lacks scopes and nothing else denied it. RequiredScopes
// names only the scopes the token lacks, every one the caller needs, so
// one re-authorization that adds them succeeds. [errors.As] finds an
// [*AuthorizationError] in it too. It is Python FastMCP's
// InsufficientScopeError.
type InsufficientScopeError struct {
	RequiredScopes []string
	// Message replaces the default message, which names the scopes.
	Message string
}

// Error returns Message, or a message that names RequiredScopes when
// Message is empty.
func (e *InsufficientScopeError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	named := strings.Join(e.RequiredScopes, ", ")
	if named == "" {
		named = "(unknown)"
	}
	return "Insufficient scope. Required: " + named
}

// Unwrap returns an [*AuthorizationError] with the same message, so code
// that handles authorization errors handles this one.
func (e *InsufficientScopeError) Unwrap() error { return &AuthorizationError{Message: e.Error()} }

// RunAuthChecks runs checks in order and reports whether they all allow,
// stopping at the first that does not. It returns the
// [*AuthorizationError] a check denied with. A check's other errors and
// panics are logged and count as denials. No checks allow. It is Python
// FastMCP's run_auth_checks.
func RunAuthChecks(ctx context.Context, a AuthContext, checks ...AuthCheck) (bool, error) {
	for _, check := range checks {
		if ok, err := evaluate(ctx, check, a); !ok || err != nil {
			return false, err
		}
	}
	return true, nil
}

// evaluate runs one check. It returns the *AuthorizationError a check
// denied with, and turns any other error or a panic into a logged denial.
func evaluate(ctx context.Context, check AuthCheck, a AuthContext) (allowed bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			authLogger(ctx).Warn("fastmcp: an auth check panicked; denying",
				"check", fmt.Sprintf("%T", check), "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			allowed, err = false, nil
		}
	}()
	// A check can consult permissions that change between identical requests.
	responsecache.PreventStorage(ctx)
	allowed, err = check.Allow(ctx, a)
	if err == nil {
		return allowed, nil
	}
	if denial, ok := errors.AsType[*AuthorizationError](err); ok {
		return false, denial
	}
	authLogger(ctx).Warn("fastmcp: an auth check failed; denying", "check", fmt.Sprintf("%T", check), "error", err)
	return false, nil
}

// authLogger returns the logger of the server whose request ctx is in.
func authLogger(ctx context.Context) *slog.Logger {
	if state, ok := ctx.Value(chainKey{}).(*chainState); ok {
		return state.server.logger()
	}
	return slog.Default()
}

// runWithShortfall runs every check, and on a denial says whether it is a
// scope shortfall: it returns the scopes the token lacks only when every
// opaque check allowed, so a denial for another reason, such as a tenant
// policy, never names a scope, and never the scopes of a component the
// caller could not use anyway. The scopes are the union over every scope
// check, so one re-authorization covers them all. It is Python FastMCP's
// run_auth_checks_with_shortfall.
func runWithShortfall(ctx context.Context, a AuthContext, checks []AuthCheck) (bool, []string, error) {
	short := false
	for _, check := range checks {
		ok, err := evaluate(ctx, check, a)
		if err != nil {
			return false, nil, err
		}
		if ok {
			continue
		}
		if _, scoped := check.(scopeCheck); !scoped {
			return false, nil, nil
		}
		short = true
	}
	if !short {
		return true, nil, nil
	}
	// Every opaque check allowed, so naming the scopes is safe. A scope
	// check that allowed lacks nothing, so the union is what is missing.
	missing := map[string]bool{}
	for _, check := range checks {
		if scoped, ok := check.(scopeCheck); ok {
			for _, scope := range scoped.missingScopes(a) {
				missing[scope] = true
			}
		}
	}
	return false, slices.Sorted(maps.Keys(missing)), nil
}

// scopeRequirements returns the scopes checks require that the token
// lacks, sorted, without running any check, and false when any check is
// opaque, because its verdict is unknown and the scopes beside it must not
// be named. It is Python FastMCP's scope_requirements.
func scopeRequirements(a AuthContext, checks []AuthCheck) ([]string, bool) {
	missing := map[string]bool{}
	for _, check := range checks {
		scoped, ok := check.(scopeCheck)
		if !ok {
			return nil, false
		}
		for _, scope := range scoped.missingScopes(a) {
			missing[scope] = true
		}
	}
	return slices.Sorted(maps.Keys(missing)), true
}

// An AuthOption gives a component checks that every request must pass to
// see or use it. Make one with [Authorize].
type AuthOption struct{ checks []AuthCheck }

// Authorize gives a tool, resource, resource template, or prompt checks
// that a request must pass, all of them, to see or use it, as Python
// FastMCP's auth= parameter does. A request that fails them sees the
// server as if the component were not registered: lists leave it out,
// lookups do not find it, a call, read, or get answers as for an unknown
// name or URI, and completion refuses its arguments as unknown. A skill
// file at the URI counts as unreadable, which hides its skill.
//
// Over stdio every check passes, because the spec gives stdio no bearer
// token and the process at the other end is local. In memory there is no
// token, so a check that needs one denies.
func Authorize(checks ...AuthCheck) AuthOption { return AuthOption{slices.Clone(checks)} }

func (o AuthOption) applyTool(c *toolConfig)         { c.auth = append(c.auth, o.checks...) }
func (o AuthOption) applyResource(c *resourceConfig) { c.auth = append(c.auth, o.checks...) }
func (o AuthOption) applyPrompt(c *promptConfig)     { c.auth = append(c.auth, o.checks...) }
