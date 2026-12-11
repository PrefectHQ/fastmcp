package oauth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/store"
)

// A TokenVerifier verifies the upstream identity provider's tokens for an
// [Proxy]. Any [fastmcp.AuthProvider] is one, such as an
// auth.JWTVerifier for the provider's JWTs.
type TokenVerifier interface {
	// VerifyToken returns the verified token, or an error that wraps
	// fastmcp.ErrInvalidToken when it is not valid, and another error
	// when it cannot tell.
	VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error)
	// RequiredScopes returns the scopes every token must have.
	RequiredScopes() []string
}

// A ConsentMode says whether an [Proxy] asks the user to approve a
// client before it sends them to the upstream identity provider: Python
// FastMCP's require_authorization_consent.
type ConsentMode int

const (
	// ConsentRequired shows the consent page on every authorization,
	// Python's True and its default. The page names the client and the
	// redirect URI its code will go to, and only the browser that
	// approved can finish the flow. It protects against a confused
	// deputy: without it, anyone who registers a client can send a user
	// a link through the proxy and receive a code for that user, since
	// the upstream provider's own consent screen names the proxy's app,
	// not the client, and skips itself for an app the user approved
	// before.
	ConsentRequired ConsentMode = iota
	// ConsentRemember shows the consent page the first time a browser
	// authorizes a client for a redirect URI and scopes, and remembers
	// the decision in a signed cookie for a year, Python's "remember". A
	// remembered decision applies only to a navigation from the proxy's
	// own site or one the user started; a link from another site gets
	// the page again.
	ConsentRemember
	// ConsentExternal skips the consent page because something in front
	// of the proxy provides the same protection, Python's "external".
	// The proxy cannot check that it does.
	ConsentExternal
	// ConsentDisabled skips the consent page, Python's False. Use it only
	// in development and tests.
	ConsentDisabled
)

// Python FastMCP's lifetimes for what an [Proxy] stores.
const (
	defaultAccessTokenExpiry          = time.Hour
	defaultAccessTokenExpiryNoRefresh = 365 * 24 * time.Hour
	defaultRefreshTokenExpiry         = 365 * 24 * time.Hour
	proxyCodeExpiry                   = 5 * time.Minute
	transactionExpiry                 = 15 * time.Minute
	// refreshReuseGrace is how long after a refresh token is rotated a
	// second presentation of it counts as a duplicate, such as two
	// concurrent refreshes or a retry after a lost response, and is only
	// refused. After it, a presentation is a replay, and ends the grant
	// (OAuth 2.1 section 4.3.1).
	refreshReuseGrace = 60 * time.Second
)

// defaultRedirectPath is the path of the callback the upstream provider
// redirects to, which its OAuth app must register.
const defaultRedirectPath = "/auth/callback"

// ProxyOptions configure an [Proxy]. They are the arguments of
// Python FastMCP's OAuthProxy; durations are its seconds.
type ProxyOptions struct {
	// UpstreamAuthorizationEndpoint and UpstreamTokenEndpoint are the
	// upstream identity provider's endpoints.
	UpstreamAuthorizationEndpoint string
	UpstreamTokenEndpoint         string
	// UpstreamClientID and UpstreamClientSecret are the credentials of the
	// proxy's OAuth app at the upstream provider. The secret may be empty
	// for a public client, and then JWTSigningKey or JWTSigningKeyBytes is
	// required.
	UpstreamClientID     string
	UpstreamClientSecret string
	// UpstreamRevocationEndpoint, when set, is the provider's RFC 7009
	// revocation endpoint, and the proxy serves its own /revoke.
	UpstreamRevocationEndpoint string
	// UpstreamAuthMethod is how the proxy authenticates to the upstream
	// token endpoint: "client_secret_basic", "client_secret_post", or
	// "none". The default is client_secret_basic with a secret and none
	// without.
	UpstreamAuthMethod string
	// TokenVerifier verifies the upstream provider's tokens on every MCP
	// request.
	TokenVerifier TokenVerifier
	// RequiredScopes are the scopes every MCP request's token must have,
	// by default the TokenVerifier's. A verifier with none of its own
	// cannot check them, so the proxy checks them against the upstream
	// scopes when AlternateVerification is set.
	RequiredScopes []string

	// BaseURL is the public URL the proxy's routes are served under.
	BaseURL string
	// ResourceBaseURL is the public base URL of the MCP endpoint, when it
	// is not BaseURL.
	ResourceBaseURL string
	// RedirectPath is the path of the callback the upstream provider's
	// OAuth app redirects to, under BaseURL. The default is
	// /auth/callback.
	RedirectPath string
	// IssuerURL is the issuer the metadata advertises, by default BaseURL.
	IssuerURL string
	// ServiceDocumentationURL is the service_documentation the metadata
	// advertises.
	ServiceDocumentationURL string

	// AllowedClientRedirectURIs are patterns, such as
	// http://localhost:*, that an MCP client's redirect URIs must match.
	// Nil lets a registered client use its registered redirect URIs, on
	// any port of a loopback one, and lets the upstream client ID use any
	// redirect URI with a safe scheme; an empty, non-nil list allows
	// none. A proxy without a consent page needs patterns, unless
	// InsecureAllowAnyClientRedirectURI is set.
	AllowedClientRedirectURIs []string
	// InsecureAllowAnyClientRedirectURI lets a proxy without a consent
	// page, under ConsentExternal or ConsentDisabled, run with
	// AllowedClientRedirectURIs nil, so that any client may register any
	// redirect URI with a safe scheme. Then anyone can register a client
	// that redirects to them, send a user signed in at the upstream
	// provider a link to authorize it, and receive a code for that user:
	// the upstream provider's own consent screen names the proxy's app,
	// not the client or where the code goes. Set it only for local
	// development and tests. A proxy that shows the consent page does not
	// need it, since there the user sees the redirect URI and approves it.
	InsecureAllowAnyClientRedirectURI bool
	// ValidScopes are the scopes clients may register and request, which
	// the metadata advertises. The default is the verifier's required
	// scopes.
	ValidScopes []string
	// SkipPKCEForwarding stops the proxy from using PKCE with the
	// upstream provider, for a provider that does not support it. PKCE
	// between the client and the proxy still applies.
	SkipPKCEForwarding bool
	// SkipResourceForwarding stops the proxy from sending the RFC 8707
	// resource to the upstream provider.
	SkipResourceForwarding bool
	// ExtraAuthorizeParams and ExtraTokenParams are sent to the upstream
	// authorization and token endpoints, such as Auth0's audience.
	ExtraAuthorizeParams map[string]string
	ExtraTokenParams     map[string]string

	// Store keeps clients, transactions, codes, and tokens. Several
	// replicas, or a Go proxy and a Python one, may share it. The
	// upstream tokens are kept in it, so wrap it with store/encrypted,
	// using [DeriveStorageKey], as Python FastMCP wraps its default store.
	Store store.Store
	// JWTSigningKey or JWTSigningKeyBytes is the key the proxy signs its
	// tokens with, as in [SigningKeyOptions]. With neither, the key is
	// derived from UpstreamClientSecret.
	JWTSigningKey      string
	JWTSigningKeyBytes []byte
	// Consent says whether users approve each client first. The zero
	// value, ConsentRequired, shows the consent page every time.
	Consent ConsentMode
	// ConsentPage configures the consent page.
	ConsentPage ConsentPage
	// IdentityAssertion, when set, accepts SEP-990 identity assertions at
	// the token endpoint, and every client may use the JWT bearer grant.
	IdentityAssertion *IdentityAssertion

	// FallbackAccessTokenExpiry is the upstream access token's lifetime
	// when the provider does not say. The default is an hour when it
	// issued a refresh token and a year when it did not.
	FallbackAccessTokenExpiry time.Duration
	// FallbackRefreshTokenExpiry is the upstream refresh token's lifetime
	// when the provider does not say. The default is a year.
	FallbackRefreshTokenExpiry time.Duration
	// AccessTokenExpiry, when set, is the lifetime of the access tokens
	// the proxy issues, in place of the upstream access token's. The
	// upstream token is still checked, and refreshed, on every request.
	// Without an upstream refresh token it cannot exceed the upstream
	// token's lifetime.
	AccessTokenExpiry time.Duration
	// TokenExpiryThreshold refreshes an upstream access token this long
	// before it expires.
	TokenExpiryThreshold time.Duration
	// ClientRegistrationTTL, when set, is how long a registered client is
	// kept without getting tokens; each token exchange and refresh starts
	// it again. Zero keeps clients forever.
	ClientRegistrationTTL time.Duration

	// CIMD resolves client IDs that are client ID metadata document URLs.
	// Nil means a [CIMDManager] with the proxy's scopes and redirect
	// patterns, unless DisableCIMD is set.
	CIMD        *CIMDManager
	DisableCIMD bool

	// HTTPClient makes the requests to the upstream provider. Nil means a
	// client that follows no redirects. Each request has a 30-second
	// timeout.
	HTTPClient *http.Client
	// Hooks customize the proxy for an upstream provider.
	Hooks ProxyHooks
	// Logger receives the proxy's warnings. Nil means slog.Default().
	Logger *slog.Logger
	// Now returns the current time, by default time.Now.
	Now func() time.Time
}

// ProxyHooks customize an [Proxy] for one upstream provider, as
// Python FastMCP's provider classes override OAuthProxy's methods. A nil
// hook keeps the default.
type ProxyHooks struct {
	// PrepareScopesForTokenExchange returns the scopes to send with the
	// upstream code exchange, given the scopes authorized. By default it
	// sends none, since some providers refuse a scope there.
	PrepareScopesForTokenExchange func(scopes []string) []string
	// PrepareScopesForUpstreamRefresh returns the scopes to send with an
	// upstream refresh. By default they are the scopes given.
	PrepareScopesForUpstreamRefresh func(scopes []string) []string
	// TranslateScopesFromIDP turns the scopes in an upstream token
	// response into the form clients use, such as Azure's scopes without
	// their API prefix.
	TranslateScopesFromIDP func(scopes []string) []string
	// ExtractUpstreamClaims returns claims to put in the tokens the proxy
	// issues, under upstream_claims, from the upstream token response.
	ExtractUpstreamClaims func(ctx context.Context, tokens map[string]any) (map[string]any, error)
	// BuildUpstreamAuthorizeURL returns the upstream authorization URL for
	// a transaction. build is the default, which a hook may call with a
	// changed transaction.
	BuildUpstreamAuthorizeURL func(txn ProxyTransaction, build func(ProxyTransaction) string) string
	// VerificationToken returns the upstream token the TokenVerifier
	// checks, such as an OIDC ID token, or "" for none. By default it is
	// the access token.
	VerificationToken func(tokens *UpstreamTokenSet) string
	// AlternateVerification says that VerificationToken is not the access
	// token, so a verified token takes the access token's value, scopes,
	// and expiry from the upstream tokens.
	AlternateVerification bool
	// Authorize starts an authorization; next is the default.
	Authorize func(ctx context.Context, client *Client, params AuthorizationParams, next func(context.Context, *Client, AuthorizationParams) (string, error)) (string, error)
	// Routes returns the proxy's routes for an MCP endpoint at mcpPath,
	// given the default ones.
	Routes func(mcpPath string, routes []fastmcp.AuthRoute) []fastmcp.AuthRoute
	// SetMCPPath is called with the MCP endpoint's path and resource URL
	// each time the proxy's routes are built.
	SetMCPPath func(mcpPath, resourceURL string)
}

// An Proxy is an authorization server for MCP clients in front of an
// upstream identity provider that does not support dynamic client
// registration, such as GitHub or Google. It is Python FastMCP's
// OAuthProxy, and a Go proxy and a Python proxy with the same options
// can share a store.
//
// Clients register with the proxy, which holds one OAuth app at the
// upstream provider. An authorization goes to the provider with the
// proxy's own callback and PKCE; the callback exchanges the provider's
// code for its tokens, and gives the client a code of the proxy's. For
// that code the client gets the proxy's own HS256 JWTs, which name the
// upstream tokens by a jti. On every MCP request the proxy looks up the
// upstream access token, verifies it with the TokenVerifier, and
// refreshes it when it has expired. Upstream tokens never reach a client.
//
// Give it to [fastmcp.WithAuth]; its routes include the callback.
type Proxy struct {
	*Provider
	opts          ProxyOptions
	verifier      TokenVerifier
	upstream      upstreamClient
	revocation    *Provider
	signingKey    []byte
	defaultScopes []string
	redirectPath  string
	logger        *slog.Logger

	issuerMu sync.Mutex
	issuer   *jwtIssuer

	locks refreshLocks

	clients        clientStore
	transactions   store.Collection[ProxyTransaction]
	codes          store.Collection[clientCode]
	upstreamTokens store.Collection[UpstreamTokenSet]
	jtis           store.Collection[jtiMapping]
	refreshTokens  store.Collection[refreshTokenMetadata]
	rotated        store.Collection[rotatedRefreshToken]
	ended          store.Collection[endedGrant]
	consentCSRF    store.Collection[consentCSRFToken]

	assertions            *assertionValidator
	revokedIdentityTokens store.Collection[float64]
}

// NewProxy returns a proxy for opts, or an error when a required
// option is missing or an option is not valid.
func NewProxy(opts ProxyOptions) (*Proxy, error) {
	if err := checkProxyOptions(opts); err != nil {
		return nil, err
	}
	logger := cmp.Or(opts.Logger, slog.Default())
	signingKey, err := DeriveSigningKey(SigningKeyOptions{
		JWTSigningKey:        opts.JWTSigningKey,
		JWTSigningKeyBytes:   opts.JWTSigningKeyBytes,
		UpstreamClientSecret: opts.UpstreamClientSecret,
		Logger:               logger,
	})
	if err != nil {
		return nil, err
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.FallbackRefreshTokenExpiry <= 0 {
		opts.FallbackRefreshTokenExpiry = defaultRefreshTokenExpiry
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	method := opts.UpstreamAuthMethod
	if method == "" {
		method = authMethodNone
		if opts.UpstreamClientSecret != "" {
			method = authMethodBasic
		}
	}
	if opts.RequiredScopes == nil {
		opts.RequiredScopes = opts.TokenVerifier.RequiredScopes()
	}
	defaultScopes := opts.ValidScopes
	if len(defaultScopes) == 0 {
		defaultScopes = opts.RequiredScopes
	}
	p := &Proxy{
		opts:          opts,
		verifier:      opts.TokenVerifier,
		upstream:      upstreamClient{clientID: opts.UpstreamClientID, clientSecret: opts.UpstreamClientSecret, method: method, http: httpClient, now: opts.Now},
		signingKey:    signingKey,
		defaultScopes: defaultScopes,
		redirectPath:  "/" + strings.TrimLeft(cmp.Or(opts.RedirectPath, defaultRedirectPath), "/"),
		logger:        logger,

		clients:        clientStore{opts.Store},
		transactions:   store.NewCollection[ProxyTransaction](opts.Store, collectionTransactions),
		codes:          store.NewCollection[clientCode](opts.Store, collectionCodes),
		upstreamTokens: store.NewCollection[UpstreamTokenSet](opts.Store, collectionUpstreamTokens),
		jtis:           store.NewCollection[jtiMapping](opts.Store, collectionJTIMappings),
		refreshTokens:  store.NewCollection[refreshTokenMetadata](opts.Store, collectionRefreshTokens),
		rotated:        store.NewCollection[rotatedRefreshToken](opts.Store, collectionRotated),
		ended:          store.NewCollection[endedGrant](opts.Store, collectionEndedGrants),
		consentCSRF:    store.NewCollection[consentCSRFToken](opts.Store, collectionConsentCSRF),

		revokedIdentityTokens: store.NewCollection[float64](opts.Store, collectionRevokedIDJAG),
	}
	p.warn()
	providerOpts := p.providerOptions()
	if p.Provider, err = NewProvider(&proxyBackend{p: p}, providerOpts); err != nil {
		return nil, err
	}
	// The proxy's patterns apply to document clients even under a CIMD
	// manager the operator built without them.
	p.documentPatterns = opts.AllowedClientRedirectURIs
	p.uncheckedRedirects = opts.AllowedClientRedirectURIs == nil
	p.revocation, _ = NewProvider(&proxyBackend{p: p, revocation: true}, providerOpts)
	if config := opts.IdentityAssertion; config != nil {
		// RFC 7523 section 3: an assertion's audience identifies the
		// authorization server, which its issuer does.
		p.assertions = newAssertionValidator(*config, p.Issuer(), opts.Store, opts.Now, logger)
	}
	return p, nil
}

// checkProxyOptions refuses options the proxy cannot work with.
func checkProxyOptions(opts ProxyOptions) error {
	switch {
	case opts.UpstreamAuthorizationEndpoint == "" || opts.UpstreamTokenEndpoint == "":
		return errors.New("oauth: UpstreamAuthorizationEndpoint and UpstreamTokenEndpoint are required")
	case opts.UpstreamClientID == "":
		return errors.New("oauth: UpstreamClientID is required")
	case opts.TokenVerifier == nil:
		return errors.New("oauth: TokenVerifier is required")
	case opts.Store == nil:
		return errors.New("oauth: Store is required; for Python FastMCP's default, wrap a store/file store with store/encrypted and DeriveStorageKey")
	case opts.ClientRegistrationTTL < 0:
		return errors.New("oauth: ClientRegistrationTTL must not be negative")
	case opts.IdentityAssertion != nil && opts.IdentityAssertion.check() != nil:
		return opts.IdentityAssertion.check()
	case opts.Consent < ConsentRequired || opts.Consent > ConsentDisabled:
		return fmt.Errorf("oauth: unknown Consent mode %d", opts.Consent)
	// Without a consent page, redirect patterns are all that stop a
	// client from sending a user's code anywhere.
	case !opts.Consent.showsConsent() && opts.AllowedClientRedirectURIs == nil && !opts.InsecureAllowAnyClientRedirectURI:
		return errors.New(`oauth: a proxy without a consent page needs AllowedClientRedirectURIs, such as []string{"http://localhost:*"}, since otherwise anyone can register a client that redirects to them and receive a code for any user who follows a link; set InsecureAllowAnyClientRedirectURI only for local development and tests`)
	}
	switch opts.UpstreamAuthMethod {
	case "", authMethodBasic, authMethodPost, authMethodNone:
		return nil
	}
	return fmt.Errorf("oauth: unsupported UpstreamAuthMethod %q; supported methods are client_secret_basic, client_secret_post, and none", opts.UpstreamAuthMethod)
}

// warn logs Python FastMCP's warnings about options that weaken the
// proxy.
func (p *Proxy) warn() {
	if p.opts.AllowedClientRedirectURIs != nil && len(p.opts.AllowedClientRedirectURIs) == 0 {
		p.logger.Warn("allowed_client_redirect_uris is empty list; no redirect URIs will be accepted. This will block all OAuth clients.")
	}
	if p.opts.InsecureAllowAnyClientRedirectURI && p.opts.AllowedClientRedirectURIs == nil && !p.opts.Consent.showsConsent() {
		p.logger.Warn("InsecureAllowAnyClientRedirectURI is set: any client may register any redirect URI, and without a consent page anyone can receive a code for a user who follows their link. Only use it for local development or testing.")
	}
	switch p.opts.Consent {
	case ConsentRequired:
		// The default, which needs no word.
	case ConsentDisabled:
		p.logger.Warn("Authorization consent screen disabled - only use for local development or testing. In production, this screen protects against confused deputy attacks.")
	case ConsentExternal:
		p.logger.Info("Built-in consent screen disabled; consent is handled externally.")
	case ConsentRemember:
		p.logger.Info("Consent screen in 'remember' mode: silent consent on return visits for previously-approved clients (with Sec-Fetch-Site gating). Set Consent to ConsentRequired for strongest protection against AS-in-the-middle attacks.")
	}
	if !p.https() && p.opts.Consent.showsConsent() {
		p.logger.Warn("Using non-secure cookies for development; deploy with HTTPS for production.")
	}
}

// providerOptions are the options of the authorization server the proxy
// serves: open registration with the proxy's scopes, revocation when the
// upstream provider revokes, and the metadata of a server whose clients
// are all public.
func (p *Proxy) providerOptions() Options {
	opts := Options{
		BaseURL:                 p.opts.BaseURL,
		ResourceBaseURL:         p.opts.ResourceBaseURL,
		IssuerURL:               p.opts.IssuerURL,
		ServiceDocumentationURL: p.opts.ServiceDocumentationURL,
		ClientRegistration: ClientRegistrationOptions{
			Enabled:       true,
			ValidScopes:   p.defaultScopes,
			DefaultScopes: p.defaultScopes,
		},
		Revocation:               p.opts.UpstreamRevocationEndpoint != "",
		RequiredScopes:           p.opts.RequiredScopes,
		UnknownClientHelp:        true,
		TokenEndpointAuthMethods: []string{authMethodNone},
	}
	if config := p.opts.IdentityAssertion; config != nil {
		opts.IdentityAssertion = true
		opts.IdentityAssertionPublicClients = config.PublicClients
	}
	if !p.opts.DisableCIMD {
		opts.CIMD = p.opts.CIMD
		if opts.CIMD == nil {
			opts.CIMD = NewCIMDManager(CIMDOptions{
				DefaultScope:            strings.Join(p.defaultScopes, " "),
				ValidScopes:             p.defaultScopes,
				AllowedRedirectPatterns: p.opts.AllowedClientRedirectURIs,
				Logger:                  p.logger,
			})
		}
		opts.TokenEndpointAuthMethods = append(opts.TokenEndpointAuthMethods, "private_key_jwt")
	}
	return opts
}

// Routes returns the authorization server's routes for an MCP endpoint at
// mcpPath, with the proxy's /revoke, its callback at RedirectPath, and
// the consent page at /consent when it shows one. It
// also binds the tokens the proxy issues to the endpoint's resource URL:
// a token's aud is that URL, and a token whose aud is not is refused.
func (p *Proxy) Routes(mcpPath string) []fastmcp.AuthRoute {
	routes := p.Provider.Routes(mcpPath)
	resource := p.ResourceURL(mcpPath)
	p.issuerMu.Lock()
	p.issuer = &jwtIssuer{issuer: p.Issuer(), audience: resource, key: p.signingKey, now: p.opts.Now}
	p.issuerMu.Unlock()
	for i, r := range routes {
		if r.Path == "/revoke" {
			routes[i].Handler = route(cors(limitBody(http.HandlerFunc(p.revocation.revoke)), http.MethodPost, http.MethodOptions), http.MethodPost, http.MethodOptions)
		}
	}
	routes = append(routes, fastmcp.AuthRoute{Path: p.redirectPath, Handler: route(http.HandlerFunc(p.callback), http.MethodGet)})
	if p.opts.Consent.showsConsent() {
		routes = append(routes, fastmcp.AuthRoute{Path: consentPath, Handler: route(limitBody(http.HandlerFunc(p.consent)), http.MethodGet, http.MethodPost)})
	}
	if p.opts.Hooks.SetMCPPath != nil {
		p.opts.Hooks.SetMCPPath(mcpPath, resource)
	}
	if p.opts.Hooks.Routes != nil {
		routes = p.opts.Hooks.Routes(mcpPath, routes)
	}
	return routes
}

// jwt returns the issuer of the proxy's tokens, or nil before Routes has
// bound them to an MCP endpoint.
func (p *Proxy) jwt() *jwtIssuer {
	p.issuerMu.Lock()
	defer p.issuerMu.Unlock()
	return p.issuer
}

// errNoRoutes is the error for a token operation before Routes, when the
// proxy does not yet know which resource its tokens are for.
var errNoRoutes = errors.New("oauth: the proxy's routes have not been built, so it has no token issuer")

// VerifyToken verifies a token the proxy issued and returns what the
// TokenVerifier says about the upstream access token it names, which is
// refreshed first when it has expired. The verified token is the upstream
// token's, with the claims the proxy's token carries under
// upstream_claims; its ClientID is the upstream provider's view of the
// client.
func (p *Proxy) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := p.loadAccessToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if verified == nil {
		return nil, fastmcp.ErrInvalidToken
	}
	return verified, nil
}

// scopeString joins scopes as Python's " ".join does.
func scopeString(scopes []string) string { return strings.Join(scopes, " ") }
