package fastmcp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrInvalidToken is the error an [AuthProvider] wraps when the bearer token
// it verifies is not valid: malformed, expired, signed by another key, for
// another audience, or short of a scope it requires. The HTTP handler
// answers such a request with 401 and error="invalid_token". Any other
// error means the provider could not tell, such as a provider of your own
// whose token database does not answer, and the handler answers 500. The
// providers in the auth package refuse a token when their JWKS or
// introspection endpoint fails, as Python FastMCP's do, so the client gets
// 401.
var ErrInvalidToken = errors.New("fastmcp: invalid token")

// A VerifiedToken is what an [AuthProvider] learned from a valid bearer
// token. It is Python FastMCP's AccessToken. [AccessToken] returns the one
// for the request being handled.
type VerifiedToken struct {
	// Token is the bearer token as the client sent it.
	Token string
	// ClientID identifies the OAuth client the token was issued to.
	ClientID string
	// Scopes are the scopes the token grants.
	Scopes []string
	// ExpiresAt is when the token expires, or the zero time when it does
	// not say. The HTTP handler refuses a token whose time has passed.
	ExpiresAt time.Time
	// Resource is the RFC 8707 resource the token was issued for, when the
	// provider knows it.
	Resource string
	// Subject is the resource owner, the token's sub claim, unique only
	// per issuer.
	Subject string
	// Claims holds every claim of a JWT, or the whole response of a token
	// introspection, as JSON decodes it, with numbers as [encoding/json.Number].
	Claims map[string]any
	// OriginalClientID is the client ID before a provider that composes
	// others, such as auth.MultiAuth, qualified it with the source that
	// verified the token. It is empty otherwise.
	OriginalClientID string
}

// An AuthProvider authenticates the HTTP requests of a server that
// [Auth] protects: it verifies bearer tokens, says which scopes every
// request needs, and serves the routes clients use to discover how to get
// a token, such as the RFC 9728 protected resource metadata. It is Python
// FastMCP's AuthProvider. The auth package holds the providers, and an
// implementation embeds [BaseAuthProvider] for every method but
// VerifyToken. Later versions may add methods with defaults on
// BaseAuthProvider, so adding one is not a breaking change for a type that
// embeds it.
//
// Auth covers HTTP only. Over stdio there is no bearer token, as the spec
// says, and [AccessToken] reports none.
type AuthProvider interface {
	// VerifyToken verifies a bearer token. It returns an error that wraps
	// [ErrInvalidToken] when the token is not valid, and another error
	// when it cannot tell.
	VerifyToken(ctx context.Context, token string) (*VerifiedToken, error)
	// RequiredScopes returns the scopes every request's token must have.
	// A token that lacks one gets 403 and error="insufficient_scope".
	RequiredScopes() []string
	// ScopesSupported returns the scopes to advertise in protected resource
	// metadata.
	ScopesSupported() []string
	// ChallengeScopes returns the scopes a WWW-Authenticate challenge asks a
	// client to request, for a request that needs the required scopes. A
	// nil required means the server-wide [AuthProvider.RequiredScopes].
	// A provider translates them here for an authorization server that
	// names scopes differently.
	ChallengeScopes(required []string) []string
	// ResourceURL returns the URL of the protected MCP endpoint served at
	// mcpPath, which protected resource metadata advertises, or "" when the
	// provider has no base URL.
	ResourceURL(mcpPath string) string
	// Routes returns the HTTP routes the provider serves besides the MCP
	// endpoint at mcpPath, such as the protected resource metadata. It is
	// called before serving, may be called more than once, and must return
	// the same routes each time.
	Routes(mcpPath string) []AuthRoute
}

// An AuthRoute is an HTTP route an [AuthProvider] serves at an exact path
// from the server's root, such as /.well-known/oauth-protected-resource/mcp.
// The handler answers every method itself.
type AuthRoute struct {
	Path    string
	Handler http.Handler
}

// BaseAuthProvider gives an [AuthProvider] Python FastMCP's defaults for
// every method but VerifyToken: no routes, Scopes as the required,
// supported, and challenge scopes, and a resource URL from the base URLs.
// Embed it, and set its fields from the provider's own options.
type BaseAuthProvider struct {
	// BaseURL is the server's public URL, such as https://api.example.com.
	BaseURL string
	// ResourceBaseURL, when set, is the base of the resource URL in place of
	// BaseURL, for a server whose OAuth routes and MCP endpoint have
	// different public bases.
	ResourceBaseURL string
	// Scopes are the scopes every request's token must have.
	Scopes []string
}

// RequiredScopes returns Scopes.
func (b BaseAuthProvider) RequiredScopes() []string { return b.Scopes }

// ScopesSupported returns Scopes.
func (b BaseAuthProvider) ScopesSupported() []string { return b.Scopes }

// ChallengeScopes returns required, or Scopes when required is nil.
func (b BaseAuthProvider) ChallengeScopes(required []string) []string {
	if required == nil {
		return b.Scopes
	}
	return required
}

// ResourceURL returns ResourceBaseURL, or BaseURL when it is empty, with
// mcpPath appended, normalized as Python FastMCP's URLs are: the scheme and
// host in lower case and a default port left out. It returns "" when both
// are empty or the base is not an http or https URL.
func (b BaseAuthProvider) ResourceURL(mcpPath string) string {
	base := b.ResourceBaseURL
	if base == "" {
		base = b.BaseURL
	}
	if base == "" {
		return ""
	}
	normalized, err := normalizeURL(base)
	if err != nil {
		return ""
	}
	if mcpPath == "" {
		return normalized
	}
	joined, err := normalizeURL(strings.TrimRight(normalized, "/") + "/" + strings.TrimLeft(mcpPath, "/"))
	if err != nil {
		return ""
	}
	return joined
}

// Routes returns no routes.
func (BaseAuthProvider) Routes(string) []AuthRoute { return nil }

// ProtectedResourceMetadataURL returns the RFC 9728 metadata URL of the
// resource at resourceURL, with /.well-known/oauth-protected-resource
// inserted between its host and its path: https://api.example.com/mcp has
// its metadata at
// https://api.example.com/.well-known/oauth-protected-resource/mcp. It
// returns "" for a URL that is not http or https.
func ProtectedResourceMetadataURL(resourceURL string) string {
	normalized, err := normalizeURL(resourceURL)
	if err != nil {
		return ""
	}
	u, _ := url.Parse(normalized)
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	return u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + path
}

// normalizeURL returns raw as Python FastMCP's pydantic AnyHttpUrl writes it:
// an http or https URL with its scheme and host in lower case, a default
// port left out, and an empty path written as "/".
func normalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", errors.New("not an http or https URL")
	}
	host, port := u.Hostname(), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	host = strings.ToLower(host)
	if defaultPort := u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443"; port != "" && !defaultPort {
		host += ":" + port
	}
	u.Host = host
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

// accessTokenKey is the context key of the request's verified token.
type accessTokenKey struct{}

// AccessToken returns the verified bearer token of the request being
// handled, and false when there is none: over stdio, in memory, on a
// server without [Auth], and outside a request. A context from [Detach]
// keeps the token of the context it was made from.
func AccessToken(ctx context.Context) (*VerifiedToken, bool) {
	token, ok := ctx.Value(accessTokenKey{}).(*VerifiedToken)
	return token, ok
}

// withAccessToken returns ctx carrying token, which AccessToken returns.
func withAccessToken(ctx context.Context, token *VerifiedToken) context.Context {
	return context.WithValue(ctx, accessTokenKey{}, token)
}
