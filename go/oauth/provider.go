package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// ClientRegistrationOptions configure RFC 7591 dynamic client
// registration. The MCP SDK's ClientRegistrationOptions.
type ClientRegistrationOptions struct {
	// Enabled serves the registration endpoint.
	Enabled bool
	// ValidScopes, when not nil, are the only scopes a client may
	// register, and the scopes the server advertises.
	ValidScopes []string
	// DefaultScopes are the scopes of a client that registers without a
	// scope.
	DefaultScopes []string
	// ClientSecretExpiry is how long an issued client secret lasts. Zero
	// means it does not expire.
	ClientSecretExpiry time.Duration
}

// Options configure a [Provider]. They are Python FastMCP's OAuthProvider
// arguments, and the route customizations its OAuth proxy makes.
type Options struct {
	// BaseURL is the public URL the provider's routes are served under,
	// such as https://api.example.com. It must be https, or http on
	// localhost, 127.0.0.1, or [::1], without a query or fragment.
	BaseURL string
	// ResourceBaseURL is the public URL of the protected MCP endpoint's
	// server, when it is not BaseURL.
	ResourceBaseURL string
	// IssuerURL is the issuer the metadata advertises, by default
	// BaseURL. A client compares it byte for byte with the URL it
	// discovered the server at (RFC 8414 section 3.3), so a server that
	// mounts its routes under a path but is discovered at the root sets it.
	IssuerURL string
	// ServiceDocumentationURL is the service_documentation the metadata
	// advertises.
	ServiceDocumentationURL string
	// ClientRegistration configures dynamic client registration.
	ClientRegistration ClientRegistrationOptions
	// Revocation serves the RFC 7009 revocation endpoint.
	Revocation bool
	// RequiredScopes are the scopes every MCP request's token must have.
	RequiredScopes []string

	// IdentityAssertion accepts the SEP-990 JWT bearer grant at the token
	// endpoint, which [Backend.ExchangeIdentityAssertion] serves, from a
	// confidential client that registered for it, and advertises it.
	IdentityAssertion bool
	// IdentityAssertionPublicClients also accepts the JWT bearer grant from
	// a public client, one whose token_endpoint_auth_method is "none".
	// SEP-990 allows only confidential clients: anyone can present a
	// public client's ID, so the assertion alone would grant the tokens.
	IdentityAssertionPublicClients bool
	// OmitIssuerFromRedirects leaves iss, the issuer (RFC 9207), off the
	// code and error redirects to a client, and stops advertising it.
	// With iss, a client that talks to several authorization servers can
	// tell which one answered, which defeats a mix-up attack.
	OmitIssuerFromRedirects bool
	// UnknownClientHelp answers an authorization request from an unknown
	// client ID with the registration endpoint: in an HTML page for a
	// browser, and in the JSON error and a Link header otherwise, so a
	// person whose client lost its registration knows what to do.
	UnknownClientHelp bool
	// CIMD, when not nil, resolves each client ID that is a client ID
	// metadata document URL from its document, authenticates those
	// clients' private_key_jwt assertions, and advertises that the server
	// accepts such client IDs. A document URL then never reaches the
	// backend's GetClient.
	CIMD *CIMDManager
	// TokenEndpointAuthMethods, when not nil, replaces the
	// token_endpoint_auth_methods_supported the metadata advertises.
	TokenEndpointAuthMethods []string
}

// A Provider is an OAuth 2.1 authorization server for an MCP server: it
// serves the authorization server metadata, authorization, token,
// registration, and revocation endpoints over a [Backend], and verifies
// the access tokens the backend issues. It is Python FastMCP's
// OAuthProvider, with the MCP SDK's handlers.
//
// Give it to [fastmcp.WithAuth]; [fastmcp.Server.Run] serves its routes.
// Each endpoint checks a request as the SDK does, with the same error
// codes and descriptions, before it calls the backend.
type Provider struct {
	fastmcp.BaseAuthProvider
	backend Backend
	opts    Options
	// base is BaseURL normalized, with no trailing slash, for endpoint
	// URLs; issuer is the issuer the metadata advertises.
	base, issuer string
	metadata     []byte
	// documentPatterns, when not nil, are redirect patterns every client
	// resolved from a client ID metadata document must also match,
	// whatever its CIMD manager allows. An OAuth proxy sets them to its
	// AllowedClientRedirectURIs, so a manager the operator built without
	// patterns cannot let a document send a user's code anywhere.
	documentPatterns []string
	// uncheckedRedirects is set by an OAuth proxy without redirect
	// patterns, whose clients' redirect URIs nobody vouched for. An error
	// at /authorize then answers 400 instead of redirecting, since the
	// redirect would reach the URI before the user sees it on the consent
	// page, which makes the server an open redirector.
	uncheckedRedirects bool

	// resources maps the canonical form of the resource URL of each MCP
	// endpoint the provider served routes for to the URL as advertised.
	mu        sync.Mutex
	resources map[string]string
}

// NewProvider returns a provider that serves backend, or an error when
// opts.BaseURL is not a valid issuer URL.
func NewProvider(backend Backend, opts Options) (*Provider, error) {
	base, ok := normalizeURL(opts.BaseURL)
	if !ok || !isHTTPURL(base) {
		return nil, fmt.Errorf("oauth: BaseURL %q is not an http or https URL", opts.BaseURL)
	}
	if err := validateIssuerURL(base); err != nil {
		return nil, err
	}
	issuer := base
	if opts.IssuerURL != "" {
		if issuer, ok = normalizeURL(opts.IssuerURL); !ok || !isHTTPURL(issuer) {
			return nil, fmt.Errorf("oauth: IssuerURL %q is not an http or https URL", opts.IssuerURL)
		}
	}
	p := &Provider{
		BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: opts.BaseURL, ResourceBaseURL: opts.ResourceBaseURL, Scopes: opts.RequiredScopes},
		backend:          backend,
		opts:             opts,
		base:             strings.TrimRight(base, "/"),
		issuer:           issuer,
		resources:        map[string]string{},
	}
	metadata, err := p.buildMetadata()
	if err != nil {
		return nil, err
	}
	p.metadata = metadata
	return p, nil
}

func isHTTPURL(u string) bool {
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}

// validateIssuerURL applies RFC 8414 section 2 to the URL the endpoints
// are built from, as the MCP SDK's validate_issuer_url does.
func validateIssuerURL(u string) error {
	parsed, _ := parsePyURL(u)
	host := parsed.hostname()
	if parsed.scheme != "https" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return errors.New("oauth: Issuer URL must be HTTPS")
	}
	if parsed.fragment != "" || strings.Contains(u, "#") {
		return errors.New("oauth: Issuer URL must not have a fragment")
	}
	if parsed.query != "" || strings.Contains(u, "?") {
		return errors.New("oauth: Issuer URL must not have a query string")
	}
	return nil
}

// Issuer returns the issuer the metadata advertises, normalized.
func (p *Provider) Issuer() string { return p.issuer }

// EndpointURL returns the URL of a route the provider serves, such as
// "/token", under its BaseURL.
func (p *Provider) EndpointURL(path string) string {
	u, _ := normalizeURL(p.base + path)
	return u
}

// VerifyToken returns the access token the backend issued, or an error
// that wraps [fastmcp.ErrInvalidToken] when the backend does not know it
// or it was not issued for this server. Once [Provider.Routes] has served
// an MCP endpoint, a token must name that endpoint's resource URL as its
// RFC 8707 resource, so a token meant for one server does not work at
// another that shares the backend; before that, only a token without a
// resource is accepted. Resources are compared in their canonical form.
func (p *Provider) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := p.backend.LoadAccessToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if verified == nil || !p.acceptsResource(verified.Resource) {
		return nil, fastmcp.ErrInvalidToken
	}
	return verified, nil
}

// acceptsResource reports whether a token issued for resource is for this
// server: one of the resources it serves, or none when it serves none.
func (p *Provider) acceptsResource(resource string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.resources) == 0 {
		return resource == ""
	}
	_, ok := p.resources[canonicalResource(resource)]
	return ok
}

// targetResource returns the resource a request for resource is bound to:
// the served URL it names, or, when it names none and the provider serves
// exactly one, that one. It returns false for a resource the provider
// does not serve.
func (p *Provider) targetResource(resource string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if resource == "" {
		if len(p.resources) == 1 {
			for _, served := range p.resources {
				return served, true
			}
		}
		return "", true
	}
	_, ok := p.resources[canonicalResource(resource)]
	return resource, ok
}

// canonicalResource returns a resource URL in the form the MCP
// specification calls canonical, for comparison: normalized as a browser
// reads it, so the scheme and host are lowercase and a default port is
// dropped, and without a trailing slash on its path, which the
// specification says implementations should not depend on. A resource
// that is not a URL is returned as given, and so matches only itself.
func canonicalResource(resource string) string {
	normalized, ok := normalizeURL(resource)
	if !ok {
		return resource
	}
	end := strings.IndexAny(normalized, "?#")
	if end < 0 {
		end = len(normalized)
	}
	return strings.TrimRight(normalized[:end], "/") + normalized[end:]
}

// ScopesSupported returns the scopes clients may register, or the
// required scopes when any scope may be registered.
func (p *Provider) ScopesSupported() []string {
	if len(p.opts.ClientRegistration.ValidScopes) > 0 {
		return p.opts.ClientRegistration.ValidScopes
	}
	return p.opts.RequiredScopes
}

// Routes returns the provider's routes for an MCP endpoint at mcpPath:
// the authorization server metadata at
// /.well-known/oauth-authorization-server, /authorize, /token, /register
// and /revoke when enabled, and the protected resource metadata. The
// endpoints are at their paths under BaseURL's path, which a program that
// serves BaseURL under a path strips before them. It also records the MCP
// endpoint's resource URL, the only resource whose tokens
// [Provider.VerifyToken] then accepts.
func (p *Provider) Routes(mcpPath string) []fastmcp.AuthRoute {
	routes := []fastmcp.AuthRoute{
		{Path: "/.well-known/oauth-authorization-server", Handler: p.metadataHandler()},
		{Path: "/authorize", Handler: route(limitBody(http.HandlerFunc(p.authorize)), http.MethodGet, http.MethodPost)},
		{Path: "/token", Handler: route(cors(limitBody(http.HandlerFunc(p.token)), http.MethodPost, http.MethodOptions), http.MethodPost, http.MethodOptions)},
	}
	if p.opts.ClientRegistration.Enabled {
		routes = append(routes, fastmcp.AuthRoute{Path: "/register", Handler: route(cors(limitBody(http.HandlerFunc(p.register)), http.MethodPost, http.MethodOptions), http.MethodPost, http.MethodOptions)})
	}
	if p.opts.Revocation {
		routes = append(routes, fastmcp.AuthRoute{Path: "/revoke", Handler: route(cors(limitBody(http.HandlerFunc(p.revoke)), http.MethodPost, http.MethodOptions), http.MethodPost, http.MethodOptions)})
	}
	if resource := p.ResourceURL(mcpPath); resource != "" {
		p.mu.Lock()
		p.resources[canonicalResource(resource)] = resource
		p.mu.Unlock()
		// The resource URL and the issuer are normalized URLs, so the
		// metadata serializes.
		prm, _ := auth.NewProtectedResourceRoute(auth.ProtectedResourceMetadata{
			Resource:             resource,
			AuthorizationServers: []string{p.issuer},
			ScopesSupported:      p.ScopesSupported(),
		})
		routes = append(routes, prm)
	}
	return routes
}

// WellKnownRoutes returns the discovery routes of [Provider.Routes], for a
// program that mounts the other routes under a path but must serve
// discovery at the root: the protected resource metadata; the
// authorization server metadata at its RFC 8414 path, which inserts the
// issuer's path after /.well-known/oauth-authorization-server; the same
// document at /.well-known/openid-configuration followed by the issuer's
// path; and, for a proxy that strips a path prefix, at
// /.well-known/openid-configuration. Python FastMCP's
// get_well_known_routes.
func (p *Provider) WellKnownRoutes(mcpPath string) []fastmcp.AuthRoute {
	var routes []fastmcp.AuthRoute
	issuerURL, _ := parsePyURL(p.issuer)
	issuerPath := strings.TrimRight(issuerURL.path, "/")
	for _, r := range p.Routes(mcpPath) {
		switch {
		case r.Path != "/.well-known/oauth-authorization-server":
			if strings.HasPrefix(r.Path, "/.well-known/") {
				routes = append(routes, r)
			}
			continue
		case issuerPath != "":
			routes = append(routes,
				fastmcp.AuthRoute{Path: r.Path + issuerPath, Handler: r.Handler},
				fastmcp.AuthRoute{Path: "/.well-known/openid-configuration" + issuerPath, Handler: r.Handler})
		default:
			routes = append(routes, r)
		}
		routes = append(routes, fastmcp.AuthRoute{Path: "/.well-known/openid-configuration", Handler: r.Handler})
	}
	return routes
}

// client looks up a client ID: a document URL through the CIMD manager,
// when the provider has one, and any other ID through the backend. A
// client the backend stored under a document URL cannot then stand in for
// the document, as in Python FastMCP's OAuthProxy.get_client.
//
// A document client's scopes are narrowed to ClientRegistration's
// ValidScopes, as a registering client's are checked against them, which
// Python does not do. When neither those nor CIMDOptions.ValidScopes are
// set, the scopes a document names are narrowed to RequiredScopes, so
// with none of them set a document gets no scope: Python's OAuthProxy
// gives its CIMD manager its valid scopes or else its required scopes, so
// that a document cannot widen what the server allows.
func (p *Provider) client(ctx context.Context, clientID string) (*Client, error) {
	if p.opts.CIMD == nil || !IsCIMDClientID(clientID) {
		return p.backend.GetClient(ctx, clientID)
	}
	client, err := p.opts.CIMD.GetClient(ctx, clientID)
	if client != nil {
		p.narrowDocumentScopes(client)
		if p.documentPatterns != nil {
			client.RedirectPolicy = patternRedirects{patterns: p.documentPatterns, policy: client.RedirectPolicy}
		}
	}
	return client, err
}

// patternRedirects is a redirect rule that also requires a match with
// one of patterns.
type patternRedirects struct {
	patterns []string
	policy   RedirectPolicy
}

func (r patternRedirects) ValidateRedirectURI(c *Client, requested *string) (string, error) {
	uri, err := r.policy.ValidateRedirectURI(c, requested)
	if err != nil {
		return "", err
	}
	if !ValidateRedirectURI(uri, r.patterns) {
		return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' does not match allowed patterns."}
	}
	return uri, nil
}

// narrowDocumentScopes narrows a document client's scopes as
// [Provider.client] describes.
func (p *Provider) narrowDocumentScopes(client *Client) {
	allowed := p.opts.ClientRegistration.ValidScopes
	if allowed == nil {
		// The manager's own ValidScopes, or the DefaultScope the server
		// set for a document that names none, are the server's choice.
		if p.opts.CIMD.validScopes != nil || client.CIMD.Scope == "" {
			return
		}
		allowed = p.opts.RequiredScopes
	}
	var kept []string
	for _, s := range client.AllowedScopes() {
		if slices.Contains(allowed, s) {
			kept = append(kept, s)
		}
	}
	client.Scope = strings.Join(kept, " ")
}

// limitBody refuses a body over maxBodySize with 413 before h reads it,
// as the MCP SDK's RequestBodyLimitMiddleware does.
func limitBody(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxBodySize {
			tooLarge(w)
			return
		}
		h.ServeHTTP(w, r)
	})
}
