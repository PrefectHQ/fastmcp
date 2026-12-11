package oauth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth"
)

// An OIDCConfiguration is an OpenID Connect discovery document (OpenID
// Connect Discovery 1.0 section 3, and RFC 8414 section 2): the members an
// [OIDCProxy] reads. Python FastMCP's OIDCConfiguration.
type OIDCConfiguration struct {
	Issuer                           string   `json:"issuer,omitempty"`
	AuthorizationEndpoint            string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint                    string   `json:"token_endpoint,omitempty"`
	UserinfoEndpoint                 string   `json:"userinfo_endpoint,omitempty"`
	JWKSURI                          string   `json:"jwks_uri,omitempty"`
	RegistrationEndpoint             string   `json:"registration_endpoint,omitempty"`
	RevocationEndpoint               string   `json:"revocation_endpoint,omitempty"`
	IntrospectionEndpoint            string   `json:"introspection_endpoint,omitempty"`
	ServiceDocumentation             string   `json:"service_documentation,omitempty"`
	ScopesSupported                  []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported           []string `json:"response_types_supported,omitempty"`
	GrantTypesSupported              []string `json:"grant_types_supported,omitempty"`
	SubjectTypesSupported            []string `json:"subject_types_supported,omitempty"`
	IDTokenSigningAlgValuesSupported []string `json:"id_token_signing_alg_values_supported,omitempty"`
	TokenEndpointAuthMethods         []string `json:"token_endpoint_auth_methods_supported,omitempty"`
	CodeChallengeMethodsSupported    []string `json:"code_challenge_methods_supported,omitempty"`
}

// check applies Python FastMCP's strict rules: the issuer and the
// authorization, token, and JWKS endpoints are http or https URLs, and the
// response types, subject types, and ID token signing algorithms are
// given.
func (c *OIDCConfiguration) check() error {
	for _, member := range []struct {
		name, value string
	}{
		{"issuer", c.Issuer},
		{"authorization_endpoint", c.AuthorizationEndpoint},
		{"token_endpoint", c.TokenEndpoint},
		{"jwks_uri", c.JWKSURI},
	} {
		if member.value == "" {
			return errors.New("oauth: Missing required configuration metadata: " + member.name)
		}
		if normalized, ok := normalizeURL(member.value); !ok || !isHTTPURL(normalized) {
			return errors.New("oauth: Invalid URL for configuration metadata: " + member.name)
		}
	}
	for _, member := range []struct {
		name   string
		values []string
	}{
		{"response_types_supported", c.ResponseTypesSupported},
		{"subject_types_supported", c.SubjectTypesSupported},
		{"id_token_signing_alg_values_supported", c.IDTokenSigningAlgValuesSupported},
	} {
		if len(member.values) == 0 {
			return errors.New("oauth: Missing required configuration metadata: " + member.name)
		}
	}
	return nil
}

// Python FastMCP's bounds on the discovery cache, which every OIDCProxy
// in a process shares.
const (
	oidcCacheTTL     = 5 * time.Minute
	oidcCacheMaxSize = 128
	// defaultOIDCTimeout bounds the discovery request, so a slow issuer
	// cannot hold up a server's start.
	defaultOIDCTimeout = 10 * time.Second
	// maxOIDCDocument caps the discovery document, so a hostile issuer
	// cannot exhaust memory. Real documents are a few kilobytes.
	maxOIDCDocument = 1 << 20
)

// oidcCacheKey names a discovery: the URL and how strictly it was
// checked. Python's key also has the timeout, which does not change the
// document.
type oidcCacheKey struct {
	url    string
	strict bool
}

type oidcCacheEntry struct {
	expires time.Time
	used    uint64
	data    []byte
}

// oidcCache keeps documents that discovery fetched and checked, so that
// building several proxies for one issuer fetches it once. A failed
// discovery is not kept. Each caller decodes its own copy.
type oidcCache struct {
	mu      sync.Mutex
	entries map[oidcCacheKey]*oidcCacheEntry
	clock   uint64
}

// discoveryCache is the process's cache.
var discoveryCache = &oidcCache{}

func (c *oidcCache) get(key oidcCacheKey, now time.Time) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !entry.expires.After(now) {
		delete(c.entries, key)
		return nil, false
	}
	c.clock++
	entry.used = c.clock
	return entry.data, true
}

func (c *oidcCache) put(key oidcCacheKey, data []byte, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[oidcCacheKey]*oidcCacheEntry{}
	}
	c.clock++
	c.entries[key] = &oidcCacheEntry{expires: now.Add(oidcCacheTTL), used: c.clock, data: data}
	for len(c.entries) > oidcCacheMaxSize {
		var oldest oidcCacheKey
		var oldestUse uint64
		for k, e := range c.entries {
			if oldestUse == 0 || e.used < oldestUse {
				oldest, oldestUse = k, e.used
			}
		}
		delete(c.entries, oldest)
	}
}

// DiscoveryOptions configure [FetchOIDCConfiguration].
type DiscoveryOptions struct {
	// SkipStrictChecks accepts a document that lacks members OpenID
	// Connect Discovery requires, Python's strict=False. A document's own
	// "strict" member is ignored, where Python lets it turn the checks off.
	SkipStrictChecks bool
	// SkipIssuerCheck accepts a document whose issuer is not the URL it
	// was fetched from, which the strict checks otherwise refuse, and
	// keeps the others. Set it only for a provider whose document names
	// an issuer that neither OpenID Connect Discovery nor RFC 8414 would
	// fetch it from, and whose host you trust to name its issuer.
	SkipIssuerCheck bool
	// Timeout bounds the request, by default 10 seconds.
	Timeout time.Duration
	// HTTPClient fetches the document. Nil means a client that follows no
	// redirects.
	HTTPClient *http.Client
	// Now returns the current time, for the cache, by default time.Now.
	Now func() time.Time
}

// FetchOIDCConfiguration fetches and checks the discovery document at
// configURL, such as
// https://accounts.example.com/.well-known/openid-configuration. A
// document that passed is kept for five minutes, for up to 128 URLs, and
// served from there to later calls.
func FetchOIDCConfiguration(ctx context.Context, configURL string, opts DiscoveryOptions) (*OIDCConfiguration, error) {
	return discoveryCache.fetch(ctx, configURL, opts)
}

func (c *oidcCache) fetch(ctx context.Context, configURL string, opts DiscoveryOptions) (*OIDCConfiguration, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	key := oidcCacheKey{url: configURL, strict: !opts.SkipStrictChecks}
	data, ok := c.get(key, now())
	if !ok {
		var err error
		if data, err = fetchDiscovery(ctx, configURL, opts); err != nil {
			return nil, err
		}
	}
	var config OIDCConfiguration
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("oauth: the OIDC configuration at %s is not valid: %w", configURL, err)
	}
	if !opts.SkipStrictChecks {
		if err := config.check(); err != nil {
			return nil, err
		}
		if !opts.SkipIssuerCheck {
			if err := checkIssuer(configURL, config.Issuer); err != nil {
				return nil, err
			}
		}
	}
	if !ok {
		c.put(key, data, now())
	}
	return &config, nil
}

// The well-known paths a discovery document is served under: OpenID
// Connect Discovery's, and RFC 8414's for authorization server metadata.
const (
	discoveryPath = "/.well-known/openid-configuration"
	metadataPath  = "/.well-known/oauth-authorization-server"
)

// checkIssuer refuses a document whose issuer is not one it could have
// been discovered from at configURL, as OpenID Connect Discovery 1.0
// section 4.3 and RFC 8414 section 3.3 require, so a host cannot point the
// proxy's verifier at another issuer's tokens. Python does not check
// this, so the check accepts each form a real provider uses:
//
//   - the issuer, less a slash that ends it, followed by either
//     well-known path, as OpenID Connect Discovery appends it;
//   - the issuer's origin, either well-known path, and the issuer's path,
//     as RFC 8414 inserts it;
//   - an issuer whose path has a segment in braces, such as Azure's
//     https://login.microsoftonline.com/{tenantid}/v2.0, which a
//     multi-tenant document names, where any one segment of configURL
//     stands for it, such as common or organizations.
//
// configURL is compared without its query or fragment.
func checkIssuer(configURL, issuer string) error {
	// The document was fetched from configURL, so it parses.
	u, _ := url.Parse(configURL)
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	fetched := strings.Split(u.String(), "/")
	base := strings.TrimSuffix(issuer, "/")
	origin, path := base, ""
	if scheme := strings.Index(base, "://"); scheme >= 0 {
		if slash := strings.IndexByte(base[scheme+3:], '/'); slash >= 0 {
			origin, path = base[:scheme+3+slash], base[scheme+3+slash:]
		}
	}
	for _, wellKnown := range []string{discoveryPath, metadataPath} {
		for _, candidate := range []string{base + wellKnown, origin + wellKnown + path} {
			if matchesIssuerURL(strings.Split(candidate, "/"), fetched) {
				return nil
			}
		}
	}
	return fmt.Errorf("oauth: the OIDC configuration at %s names the issuer %q, but OpenID Connect Discovery requires the issuer to be the URL the document was fetched from, less %s; set SkipIssuerCheck to accept it", configURL, issuer, discoveryPath)
}

// matchesIssuerURL reports whether the URL split into fetched segments is
// candidate's, where a path segment of candidate in braces stands for any
// one segment that is not empty. Segments 0 to 2 are the scheme, the
// empty segment before the host, and the host, which must match exactly.
func matchesIssuerURL(candidate, fetched []string) bool {
	if len(candidate) != len(fetched) {
		return false
	}
	for i, segment := range candidate {
		templated := i > 2 && isTemplateSegment(segment)
		if segment != fetched[i] && (!templated || fetched[i] == "") {
			return false
		}
	}
	return true
}

// isTemplateSegment reports whether a path segment is a template in
// braces, such as {tenantid}.
func isTemplateSegment(segment string) bool {
	return len(segment) > 2 && segment[0] == '{' && segment[len(segment)-1] == '}'
}

// fetchDiscovery GETs the document.
func fetchDiscovery(ctx context.Context, configURL string, opts DiscoveryOptions) ([]byte, error) {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(opts.Timeout, defaultOIDCTimeout))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, configURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("oauth: unable to get OIDC configuration for config url %s: %w", configURL, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oauth: unable to get OIDC configuration for config url %s: %w", configURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	// Python's raise_for_status refuses only statuses outside 2xx.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("oauth: unable to get OIDC configuration for config url %s: status %d", configURL, resp.StatusCode)
	}
	// Reading one byte past the cap tells a document that is too large
	// from one that fits exactly, which a truncated read would turn into
	// a misleading JSON error.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOIDCDocument+1))
	if err != nil {
		return nil, fmt.Errorf("oauth: unable to get OIDC configuration for config url %s: %w", configURL, err)
	}
	if len(data) > maxOIDCDocument {
		return nil, fmt.Errorf("oauth: the OIDC configuration at %s is larger than %d bytes", configURL, maxOIDCDocument)
	}
	return data, nil
}

// OIDCProxyOptions configure an [OIDCProxy]: Python FastMCP's OIDCProxy
// arguments. The upstream endpoints come from the discovery document, so
// Proxy's UpstreamAuthorizationEndpoint, UpstreamTokenEndpoint,
// UpstreamRevocationEndpoint, and ServiceDocumentationURL are filled in.
type OIDCProxyOptions struct {
	// ConfigURL is the provider's discovery document URL.
	ConfigURL string
	// Discovery configures the fetch of the document.
	Discovery DiscoveryOptions
	// Audience is the audience the provider's access tokens name. It is
	// sent as the audience parameter to its authorization and token
	// endpoints, under the extra parameters, and the default verifier
	// checks it.
	Audience string
	// Algorithm and RequiredScopes configure the default verifier. They
	// cannot be combined with Proxy.TokenVerifier.
	Algorithm      string
	RequiredScopes []string
	// VerifyIDToken verifies the OIDC ID token in place of the access
	// token, for a provider whose access tokens are opaque. The default
	// verifier then checks that the ID token's audience is the client ID,
	// and the required scopes are checked against the upstream scopes.
	VerifyIDToken bool
	// NewTokenVerifier, when set, builds the default verifier in place of
	// an auth.JWTVerifier, as a provider's get_token_verifier does in
	// Python.
	NewTokenVerifier func(config *OIDCConfiguration, opts auth.JWTOptions) (TokenVerifier, error)
	// Proxy configures the proxy. Its UpstreamClientID is required.
	Proxy ProxyOptions
}

// An OIDCProxy is an [Proxy] for an OpenID Connect provider,
// configured from the provider's discovery document. Python FastMCP's
// OIDCProxy.
type OIDCProxy struct {
	*Proxy
	// Configuration is the provider's discovery document.
	Configuration *OIDCConfiguration
}

// NewOIDCProxy fetches the provider's discovery document and returns a
// proxy for it, or an error when the document cannot be fetched or fails
// the strict checks, or an option is missing or conflicts.
func NewOIDCProxy(ctx context.Context, opts OIDCProxyOptions) (*OIDCProxy, error) {
	proxy := opts.Proxy
	switch {
	case opts.ConfigURL == "":
		return nil, errors.New("oauth: Missing required config URL")
	case proxy.UpstreamClientID == "":
		return nil, errors.New("oauth: Missing required client id")
	case proxy.UpstreamClientSecret == "" && proxy.JWTSigningKey == "" && len(proxy.JWTSigningKeyBytes) == 0:
		return nil, errors.New("oauth: Either UpstreamClientSecret or a JWT signing key must be provided")
	case proxy.BaseURL == "":
		return nil, errors.New("oauth: Missing required base URL")
	case proxy.TokenVerifier != nil && opts.Algorithm != "":
		return nil, errors.New("oauth: Cannot specify Algorithm when providing a custom TokenVerifier")
	case proxy.TokenVerifier != nil && opts.RequiredScopes != nil:
		return nil, errors.New("oauth: Cannot specify RequiredScopes when providing a custom TokenVerifier")
	}
	config, err := FetchOIDCConfiguration(ctx, opts.ConfigURL, opts.Discovery)
	if err != nil {
		return nil, err
	}
	if config.AuthorizationEndpoint == "" || config.TokenEndpoint == "" {
		return nil, errors.New("oauth: Missing required OIDC endpoints")
	}
	if proxy.TokenVerifier == nil {
		if proxy.TokenVerifier, err = newOIDCVerifier(config, opts); err != nil {
			return nil, err
		}
	}
	proxy.UpstreamAuthorizationEndpoint = config.AuthorizationEndpoint
	proxy.UpstreamTokenEndpoint = config.TokenEndpoint
	proxy.UpstreamRevocationEndpoint = config.RevocationEndpoint
	proxy.ServiceDocumentationURL = config.ServiceDocumentation
	if opts.Audience != "" {
		proxy.ExtraAuthorizeParams = withAudience(opts.Audience, proxy.ExtraAuthorizeParams)
		proxy.ExtraTokenParams = withAudience(opts.Audience, proxy.ExtraTokenParams)
	}
	if opts.VerifyIDToken {
		proxy.Hooks.VerificationToken = idToken(cmp.Or(proxy.Logger, slog.Default()))
		proxy.Hooks.AlternateVerification = true
		// The verifier checks no scopes, since an ID token has none, so
		// the required scopes are the proxy's own, checked against the
		// upstream scopes.
		if proxy.RequiredScopes == nil {
			proxy.RequiredScopes = opts.RequiredScopes
		}
	}
	p, err := NewProxy(proxy)
	if err != nil {
		return nil, err
	}
	return &OIDCProxy{Proxy: p, Configuration: config}, nil
}

// newOIDCVerifier builds the default verifier: the provider's JWTs,
// signed by its JWKS and naming its issuer. An ID token's audience is the
// client ID (OpenID Connect Core section 2) and it carries no scopes.
func newOIDCVerifier(config *OIDCConfiguration, opts OIDCProxyOptions) (TokenVerifier, error) {
	jwtOpts := auth.JWTOptions{
		JWKSURI:        config.JWKSURI,
		Issuer:         []string{config.Issuer},
		Algorithm:      opts.Algorithm,
		RequiredScopes: opts.RequiredScopes,
		HTTPClient:     opts.Discovery.HTTPClient,
		Logger:         opts.Proxy.Logger,
	}
	if opts.Audience != "" {
		jwtOpts.Audience = []string{opts.Audience}
	}
	if opts.VerifyIDToken {
		jwtOpts.Audience = []string{opts.Proxy.UpstreamClientID}
		jwtOpts.RequiredScopes = nil
	}
	if opts.NewTokenVerifier != nil {
		return opts.NewTokenVerifier(config, jwtOpts)
	}
	// An empty issuer would make the verifier accept exactly the tokens
	// that carry no iss claim. Python's verifier checks for the issuer
	// "None" there, which no real provider's tokens name, so refusing to
	// build the proxy fails just as closed, and sooner.
	if config.Issuer == "" {
		return nil, errors.New("oauth: the OIDC configuration names no issuer to verify tokens against")
	}
	// A multi-tenant issuer, such as Azure's
	// https://login.microsoftonline.com/{tenantid}/v2.0, stands for every
	// tenant's issuer, and no token names the template itself, so the
	// default verifier would refuse every token. Accepting any tenant
	// would let any tenant's users in, so the operator names the tenants.
	if templatedIssuer(config.Issuer) {
		return nil, fmt.Errorf("oauth: the OIDC configuration's issuer %q stands for many tenants; set NewTokenVerifier, or Proxy.TokenVerifier, to a verifier that names the issuers of the tenants to accept", config.Issuer)
	}
	return auth.NewJWTVerifier(jwtOpts)
}

// templatedIssuer reports whether a path segment of issuer is a template
// in braces, which the issuer check lets stand for any one segment.
func templatedIssuer(issuer string) bool {
	segments := strings.Split(issuer, "/")
	return slices.ContainsFunc(segments[min(3, len(segments)):], isTemplateSegment)
}

// withAudience returns params with audience set, unless params sets it.
func withAudience(audience string, params map[string]string) map[string]string {
	merged := map[string]string{"audience": audience}
	for k, v := range params {
		merged[k] = v
	}
	return merged
}

// idToken returns the verification token of a proxy that verifies ID
// tokens. A grant without one is refused, and the warning says why.
func idToken(logger *slog.Logger) func(set *UpstreamTokenSet) string {
	return func(set *UpstreamTokenSet) string {
		token, _ := set.RawTokenData["id_token"].(string)
		if token == "" {
			logger.Warn("verify_id_token is enabled but no id_token found in upstream token response")
		}
		return token
	}
}
