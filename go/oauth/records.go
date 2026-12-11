package oauth

import (
	"crypto/subtle"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// The grant types the token endpoint knows.
const (
	GrantAuthorizationCode = "authorization_code"
	GrantRefreshToken      = "refresh_token"
	// GrantJWTBearer is the RFC 7523 JWT bearer grant, which SEP-990
	// identity assertion uses to present an ID-JAG.
	GrantJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer" //nolint:gosec // G101: a URN, not a credential
)

// defaultGrantTypes are the grant types of a client that names none
// (RFC 7591 section 2).
var defaultGrantTypes = []string{GrantAuthorizationCode, GrantRefreshToken}

// A Client is a registered OAuth client: its RFC 7591 metadata and the
// credentials the server issued. It is the MCP SDK's
// OAuthClientInformationFull, and its JSON form is that model's, member
// for member and in the same order.
type Client struct {
	// ResponseTypes defaults to ["code"].
	ResponseTypes []string `json:"response_types"`
	// Scope is the space-separated scopes the client may request, or ""
	// for none.
	Scope           string          `json:"scope,omitempty"`
	ClientName      string          `json:"client_name,omitempty"`
	ClientURI       string          `json:"client_uri,omitempty"`
	LogoURI         string          `json:"logo_uri,omitempty"`
	Contacts        []string        `json:"contacts,omitzero"`
	TOSURI          string          `json:"tos_uri,omitempty"`
	PolicyURI       string          `json:"policy_uri,omitempty"`
	JWKSURI         string          `json:"jwks_uri,omitempty"`
	JWKS            json.RawMessage `json:"jwks,omitempty"`
	SoftwareID      string          `json:"software_id,omitempty"`
	SoftwareVersion string          `json:"software_version,omitempty"`
	// RedirectURIs are the client's redirect URIs, each normalized as a
	// browser reads it.
	RedirectURIs []string `json:"redirect_uris,omitzero"`
	// TokenEndpointAuthMethod is how the client authenticates to the
	// token endpoint: "client_secret_post", "client_secret_basic",
	// "none", or "private_key_jwt".
	TokenEndpointAuthMethod string `json:"token_endpoint_auth_method,omitempty"`
	// GrantTypes defaults to authorization_code and refresh_token.
	GrantTypes []string `json:"grant_types"`
	// ApplicationType is "web", "native", or "" when not set.
	ApplicationType string `json:"application_type,omitempty"`
	ClientID        string `json:"client_id"`
	ClientSecret    string `json:"client_secret,omitempty"`
	// ClientIDIssuedAt and ClientSecretExpiresAt are Unix times. A nil
	// ClientSecretExpiresAt, or 0, means the secret does not expire.
	ClientIDIssuedAt      *int64 `json:"client_id_issued_at,omitempty"`
	ClientSecretExpiresAt *int64 `json:"client_secret_expires_at,omitempty"`
	// Issuer is the authorization server the client registered with,
	// which an SDK client records (SEP-2352).
	Issuer string `json:"issuer,omitempty"`

	// RedirectPolicy decides which redirect URIs the client may use. Nil
	// means the MCP SDK's rule, [ExactRedirects]. It is not stored with
	// the client.
	RedirectPolicy RedirectPolicy `json:"-"`
	// CIMD is the client ID metadata document of a client whose ID is the
	// document's URL, which [CIMDManager] fetched. It is not stored with
	// the client.
	CIMD *CIMDDocument `json:"-"`
	// ClientSecretSHA256 is the SHA-256 hash of the client secret, in
	// lowercase hex, which a backend may give in place of ClientSecret so
	// that it need not keep the secret. [StoreBackend] does. It is not
	// part of the client's JSON.
	ClientSecretSHA256 string `json:"-"`
}

// hasSecret reports whether the client has a secret to check.
func (c *Client) hasSecret() bool { return c.ClientSecret != "" || c.ClientSecretSHA256 != "" }

// secretMatches reports whether presented is the client's secret,
// comparing in constant time.
func (c *Client) secretMatches(presented string) bool {
	if c.ClientSecret != "" {
		return subtle.ConstantTimeCompare([]byte(c.ClientSecret), []byte(presented)) == 1
	}
	return subtle.ConstantTimeCompare([]byte(c.ClientSecretSHA256), []byte(hashed(presented))) == 1
}

// MarshalJSON writes the client as the MCP SDK writes it, with the default
// response and grant types filled in.
func (c Client) MarshalJSON() ([]byte, error) {
	type plain Client
	p := plain(c)
	if p.ResponseTypes == nil {
		p.ResponseTypes = []string{"code"}
	}
	if p.GrantTypes == nil {
		p.GrantTypes = slices.Clone(defaultGrantTypes)
	}
	return marshalPython(p)
}

// AllowedScopes returns the scopes the client registered.
func (c *Client) AllowedScopes() []string {
	if c.Scope == "" {
		return nil
	}
	return strings.Split(c.Scope, " ")
}

// ValidateScope returns the scopes a request asks for, split from scope,
// or an [AuthorizeError] with invalid_scope when one is not among the
// client's. A nil scope, a request without the parameter, returns nil.
// It is the MCP SDK's validate_scope, which splits at every single space.
func (c *Client) ValidateScope(scope *string) ([]string, error) {
	if scope == nil {
		return nil, nil
	}
	requested := strings.Split(*scope, " ")
	allowed := c.AllowedScopes()
	for _, s := range requested {
		if !slices.Contains(allowed, s) {
			return nil, &AuthorizeError{Code: "invalid_scope", Description: "Client was not registered with scope " + s}
		}
	}
	return requested, nil
}

// ValidateRedirectURI returns the redirect URI to use for a request that
// gave requested, or did not give one when requested is nil, under the
// client's RedirectPolicy.
func (c *Client) ValidateRedirectURI(requested *string) (string, error) {
	policy := c.RedirectPolicy
	if policy == nil {
		policy = ExactRedirects{}
	}
	return policy.ValidateRedirectURI(c, requested)
}

// A RedirectPolicy decides which redirect URI an authorization request may
// use. It refuses a URI with an [InvalidRedirectURIError], whose message
// the client sees; the authorize endpoint answers any other error with a
// 500 and no detail.
type RedirectPolicy interface {
	// ValidateRedirectURI returns the redirect URI to use for a request
	// from client that gave requested, already normalized, or gave none
	// when requested is nil.
	ValidateRedirectURI(client *Client, requested *string) (string, error)
}

// An InvalidRedirectURIError says why a redirect URI is refused.
type InvalidRedirectURIError struct{ Message string }

// Error returns the message, which the authorize endpoint sends as the
// error_description.
func (e *InvalidRedirectURIError) Error() string { return e.Message }

// ExactRedirects is the MCP SDK's redirect rule: a requested URI must be
// one the client registered, after both are normalized, and a request may
// leave it out only when the client registered exactly one.
type ExactRedirects struct{}

// ValidateRedirectURI applies the rule.
func (ExactRedirects) ValidateRedirectURI(c *Client, requested *string) (string, error) {
	if requested != nil {
		if !slices.Contains(c.RedirectURIs, *requested) {
			return "", &InvalidRedirectURIError{"Redirect URI '" + *requested + "' not registered for client"}
		}
		return *requested, nil
	}
	if len(c.RedirectURIs) == 1 {
		return c.RedirectURIs[0], nil
	}
	return "", &InvalidRedirectURIError{"redirect_uri must be specified unless the client has exactly one registered URI"}
}

// AuthorizationParams are the checked parameters of an authorization
// request, which [Backend.Authorize] receives. The MCP SDK's
// AuthorizationParams.
type AuthorizationParams struct {
	// State is the client's state, or "" when the request had none.
	State string
	// Scopes are the scopes requested, or nil when the request named
	// none.
	Scopes []string
	// CodeChallenge is the PKCE S256 challenge.
	CodeChallenge string
	// RedirectURI is where the code goes, normalized.
	RedirectURI string
	// RedirectURIProvidedExplicitly is whether the request named the
	// redirect URI, which the token request must then repeat.
	RedirectURIProvidedExplicitly bool
	// Resource is the RFC 8707 resource indicator: one of the server's
	// resource URLs, as the request named it, or the server's only one
	// when the request named none. It is "" only when the request named
	// none and the server serves no single resource URL.
	Resource string
}

// An AuthorizationCode is what a [Backend] keeps about a code it issued,
// which the token endpoint checks before it calls
// [Backend.ExchangeAuthorizationCode].
type AuthorizationCode struct {
	Code                          string
	Scopes                        []string
	ExpiresAt                     time.Time
	ClientID                      string
	CodeChallenge                 string
	RedirectURI                   string
	RedirectURIProvidedExplicitly bool
	Resource                      string
	// Subject is the resource owner, for the tokens the code buys.
	Subject string
}

// A RefreshToken is what a [Backend] keeps about a refresh token it
// issued.
type RefreshToken struct {
	Token    string
	ClientID string
	Scopes   []string
	// ExpiresAt is the zero time for a token that does not expire.
	ExpiresAt time.Time
	Resource  string
	Subject   string
}

// IdentityAssertionParams are the checked parameters of a SEP-990 JWT
// bearer grant, which [Backend.ExchangeIdentityAssertion] receives.
type IdentityAssertionParams struct {
	// Assertion is the ID-JAG, a signed JWT.
	Assertion string
	// Scopes are the scopes requested, or nil.
	Scopes []string
	// Resource is the RFC 8707 resource indicator: one of the server's
	// resource URLs, as the request named it, or the server's only one
	// when the request named none. It is "" only when the request named
	// none and the server serves no single resource URL.
	Resource string
}

// A Token is the token endpoint's success response (RFC 6749 section
// 5.1). The MCP SDK's OAuthToken.
type Token struct {
	AccessToken string
	// ExpiresIn is the access token's lifetime in seconds, or 0 when not
	// given.
	ExpiresIn int
	// Scopes are the scopes granted, written space-separated. Nil leaves
	// the scope member out; an empty, non-nil list writes "".
	Scopes       []string
	RefreshToken string
}

// MarshalJSON writes the response as the MCP SDK does, with the token type
// Bearer.
func (t Token) MarshalJSON() ([]byte, error) {
	out := struct {
		AccessToken  string  `json:"access_token"`
		TokenType    string  `json:"token_type"`
		ExpiresIn    int     `json:"expires_in,omitempty"`
		Scope        *string `json:"scope,omitempty"`
		RefreshToken string  `json:"refresh_token,omitempty"`
	}{AccessToken: t.AccessToken, TokenType: "Bearer", ExpiresIn: t.ExpiresIn, RefreshToken: t.RefreshToken}
	if t.Scopes != nil {
		scope := strings.Join(t.Scopes, " ")
		out.Scope = &scope
	}
	return marshalPython(out)
}

// An AuthorizeError refuses an authorization request with an RFC 6749
// section 4.1.2.1 error code, which goes back to the client's redirect
// URI. The MCP SDK's AuthorizeError.
type AuthorizeError struct {
	Code        string
	Description string
}

// Error returns "oauth: " and the code, with the description after a
// colon when there is one.
func (e *AuthorizeError) Error() string { return errorText(e.Code, e.Description) }

// A TokenError refuses a token request with an RFC 6749 section 5.2 error
// code. The MCP SDK's TokenError.
type TokenError struct {
	Code        string
	Description string
}

// Error returns "oauth: " and the code, with the description after a
// colon when there is one.
func (e *TokenError) Error() string { return errorText(e.Code, e.Description) }

// A RegistrationError refuses a client registration with an RFC 7591
// section 3.2.2 error code. The MCP SDK's RegistrationError.
type RegistrationError struct {
	Code        string
	Description string
}

// Error returns "oauth: " and the code, with the description after a
// colon when there is one.
func (e *RegistrationError) Error() string { return errorText(e.Code, e.Description) }

func errorText(code, description string) string {
	if description == "" {
		return "oauth: " + code
	}
	return "oauth: " + code + ": " + description
}
