package oauth

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/prefectlabs/fastmcp-go/store"
)

// proxyBackend is the [Backend] an [Proxy] serves: Python FastMCP's
// OAuthProxy methods that the MCP SDK's handlers call. The proxy serves
// its /revoke from a second provider over a proxyBackend with revocation
// set, which loads tokens as Python FastMCP's RevocationProvider does.
type proxyBackend struct {
	BaseBackend
	p          *Proxy
	revocation bool
}

// placeholderRedirectURI is the redirect URI of a client that registered
// none, which supplies one at authorization.
const placeholderRedirectURI = "http://localhost/"

// GetClient returns a registered client, or a client made up for the
// upstream provider's own client ID, since some MCP clients skip
// registration and send that ID. Client IDs that are document URLs never
// reach it: the provider resolves them through CIMD.
func (b *proxyBackend) GetClient(ctx context.Context, clientID string) (*Client, error) {
	p := b.p
	record, ok, err := p.clients.Get(ctx, clientID)
	if err != nil {
		return nil, err
	}
	if ok {
		client := record.Client
		patterns := record.AllowedRedirectURIPatterns
		if p.opts.AllowedClientRedirectURIs != nil {
			patterns = p.opts.AllowedClientRedirectURIs
		}
		client.RedirectPolicy = proxyRedirects{patterns: patterns}
		client.GrantTypes = p.grantTypes(client.grantTypes())
		return &client, nil
	}
	if clientID != p.opts.UpstreamClientID {
		return nil, nil
	}
	return &Client{
		ClientID:                clientID,
		RedirectURIs:            []string{placeholderRedirectURI},
		GrantTypes:              p.grantTypes([]string{GrantAuthorizationCode, GrantRefreshToken}),
		Scope:                   scopeString(p.defaultScopes),
		TokenEndpointAuthMethod: authMethodNone,
		RedirectPolicy:          proxyRedirects{patterns: p.opts.AllowedClientRedirectURIs, unregistered: p.opts.Consent.showsConsent() || p.opts.InsecureAllowAnyClientRedirectURI},
	}, nil
}

// RegisterClient stores a client the registration endpoint checked, as a
// public client: the proxy authenticates to the upstream provider itself,
// so it issues clients no secret. It changes client, which the endpoint
// then answers with, to match what it stores.
func (b *proxyBackend) RegisterClient(ctx context.Context, client *Client) error {
	p := b.p
	if client.ApplicationType == "" {
		client.ApplicationType = "native"
	}
	for _, uri := range client.RedirectURIs {
		if hasUserinfo(uri) {
			return &RegistrationError{Code: "invalid_redirect_uri", Description: "Redirect URI '" + uri + "' must not contain userinfo."}
		}
		if !ValidateRedirectURI(uri, p.opts.AllowedClientRedirectURIs) {
			return &RegistrationError{Code: "invalid_redirect_uri", Description: "Redirect URI '" + uri + "' is not allowed."}
		}
		if !RedirectAllowedForApplicationType(uri, client.ApplicationType) {
			return &RegistrationError{Code: "invalid_redirect_uri", Description: "Redirect URI '" + uri + "' is not allowed for application_type '" + client.ApplicationType + "'."}
		}
	}
	redirectURIs := client.RedirectURIs
	if len(redirectURIs) == 0 {
		// A client may register no redirect URI and name one when it
		// authorizes. A web client never could, since the placeholder is
		// loopback http.
		if client.ApplicationType == "web" {
			return &RegistrationError{
				Code:        "invalid_redirect_uri",
				Description: "redirect_uris is required for application_type 'web'; web clients must register a non-loopback https redirect URI.",
			}
		}
		redirectURIs = []string{placeholderRedirectURI}
	}
	scope := client.Scope
	if scope == "" {
		scope = scopeString(p.defaultScopes)
	}
	record := proxyClient{
		Client: Client{
			ClientID:                client.ClientID,
			RedirectURIs:            redirectURIs,
			GrantTypes:              client.grantTypes(),
			Scope:                   scope,
			TokenEndpointAuthMethod: authMethodNone,
			ApplicationType:         client.ApplicationType,
			ClientName:              client.ClientName,
		},
		AllowedRedirectURIPatterns: p.opts.AllowedClientRedirectURIs,
	}
	if err := p.clients.Put(ctx, client.ClientID, record, p.registrationTTL()); err != nil {
		return err
	}
	client.TokenEndpointAuthMethod = authMethodNone
	client.ClientSecret = ""
	client.ClientSecretExpiresAt = nil
	return nil
}

// grantTypes returns a client's grant types, with the JWT bearer grant
// when the proxy accepts identity assertions: registration refuses that
// grant, so a client that registers cannot ask for it, and Python
// FastMCP's proxy gives it to every client.
func (p *Proxy) grantTypes(registered []string) []string {
	if p.opts.IdentityAssertion != nil && !slices.Contains(registered, GrantJWTBearer) {
		return append(slices.Clone(registered), GrantJWTBearer)
	}
	return registered
}

// registrationTTL is how long a registration is kept.
func (p *Proxy) registrationTTL() time.Duration {
	if p.opts.ClientRegistrationTTL > 0 {
		return p.opts.ClientRegistrationTTL
	}
	return store.NoExpiry
}

// renewRegistration starts a stored registration's lifetime again, after
// the client got tokens, so that clients in use keep their registration
// and abandoned ones expire.
func (p *Proxy) renewRegistration(ctx context.Context, clientID string) error {
	if p.opts.ClientRegistrationTTL <= 0 {
		return nil
	}
	record, ok, err := p.clients.Get(ctx, clientID)
	if err != nil || !ok {
		return err
	}
	return p.clients.Put(ctx, clientID, record, p.opts.ClientRegistrationTTL)
}

// hasUserinfo reports whether uri has userinfo, as in
// https://claude.ai@evil.example/cb, which reads as one host and goes to
// another. The proxy refuses such a redirect URI whatever its patterns:
// the consent page shows it to the user, and no real client needs one.
func hasUserinfo(uri string) bool {
	u, err := parsePyURL(uri)
	return err == nil && strings.Contains(u.netloc, "@")
}

// userinfoRefused is the error for a redirect URI with userinfo.
func userinfoRefused(uri string) error {
	return &InvalidRedirectURIError{"Redirect URI '" + uri + "' must not contain userinfo."}
}

// proxyRedirects is the redirect rule of a client registered with the
// proxy, Python FastMCP's ProxyDCRClient.validate_redirect_uri for a
// client without a CIMD document. With patterns, a redirect URI must
// match one; without, it must be one the client registered, on any port
// when it is loopback, since a native client listens on whatever port is
// free. Unsafe schemes, and URIs the client's application_type forbids,
// are refused either way.
type proxyRedirects struct {
	patterns []string
	// unregistered allows any redirect URI when there are no patterns,
	// for the client the proxy makes up for the upstream client ID, which
	// is public. It is set when the proxy shows the consent page, which
	// shows the user the redirect URI, as Python allows it, and otherwise
	// only with InsecureAllowAnyClientRedirectURI.
	unregistered bool
}

func (r proxyRedirects) ValidateRedirectURI(c *Client, requested *string) (string, error) {
	uri, err := r.validate(c, requested)
	if err == nil && hasUserinfo(uri) {
		return "", userinfoRefused(uri)
	}
	return uri, err
}

// validate applies the rule, without the userinfo check.
func (r proxyRedirects) validate(c *Client, requested *string) (string, error) {
	if requested == nil {
		resolved, err := ExactRedirects{}.ValidateRedirectURI(c, nil)
		if err != nil {
			return "", err
		}
		if !ValidateRedirectURI(resolved, r.patterns) {
			return "", &InvalidRedirectURIError{"Redirect URI '" + resolved + "' does not match allowed patterns."}
		}
		return resolved, checkApplicationType(c, resolved)
	}
	uri := *requested
	if !ValidateRedirectURI(uri, nil) {
		return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' uses an unsafe scheme."}
	}
	if err := checkApplicationType(c, uri); err != nil {
		return "", err
	}
	switch {
	case r.patterns != nil && ValidateRedirectURI(uri, r.patterns):
		return uri, nil
	case r.patterns != nil:
		return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' does not match allowed patterns."}
	case r.unregistered || MatchesRegisteredRedirectURI(uri, c.RedirectURIs):
		return uri, nil
	}
	return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' not registered for client"}
}
