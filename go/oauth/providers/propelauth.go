package providers

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// PropelAuthTokenIntrospectionOverrides change how a PropelAuth provider's
// [auth.IntrospectionTokenVerifier] asks PropelAuth about tokens: Python
// FastMCP's PropelAuthTokenIntrospectionOverrides. Zero values keep the
// verifier's defaults.
type PropelAuthTokenIntrospectionOverrides struct {
	// Timeout bounds each introspection request, by default 10 seconds.
	Timeout time.Duration
	// CacheTTL, when set, keeps a successful verification this long.
	CacheTTL time.Duration
	// MaxCacheSize caps the verifications kept. Zero means 10,000.
	MaxCacheSize int
	// HTTPClient sends the introspection requests.
	HTTPClient *http.Client
}

// PropelAuthOptions configure [NewPropelAuth].
type PropelAuthOptions struct {
	// AuthURL is the PropelAuth Auth URL from the Backend Integration
	// page, such as https://auth.example.com. Required.
	AuthURL string
	// IntrospectionClientID and IntrospectionClientSecret are the
	// introspection credentials from the PropelAuth dashboard. Required.
	IntrospectionClientID     string
	IntrospectionClientSecret string
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// RequiredScopes are the scopes every token must grant.
	RequiredScopes []string
	// ScopesSupported are the scopes protected resource metadata
	// advertises, by default RequiredScopes.
	ScopesSupported []string
	// ResourceName and ResourceDocumentation describe the server in
	// protected resource metadata.
	ResourceName          string
	ResourceDocumentation string
	// Resource, when set, is the RFC 8707 resource URI of this server,
	// such as https://api.example.com/mcp, and a token is accepted only
	// when its aud is exactly it. Set it when several MCP servers share a
	// PropelAuth authorization server.
	Resource string
	// TokenIntrospectionOverrides change how tokens are introspected.
	TokenIntrospectionOverrides PropelAuthTokenIntrospectionOverrides
}

// NewPropelAuth returns an [auth.RemoteAuthProvider] for PropelAuth, which
// verifies tokens with PropelAuth's RFC 7662 introspection endpoint and
// serves PropelAuth's authorization server metadata at
// /.well-known/oauth-authorization-server: Python FastMCP's
// PropelAuthProvider.
func NewPropelAuth(opts PropelAuthOptions) (*auth.RemoteAuthProvider, error) {
	if err := requireField("PropelAuth", "an AuthURL", opts.AuthURL); err != nil {
		return nil, err
	}
	authURL := strings.TrimSuffix(opts.AuthURL, "/")
	overrides := opts.TokenIntrospectionOverrides
	introspection, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: authURL + "/oauth/2.1/introspect",
		ClientID:         opts.IntrospectionClientID,
		ClientSecret:     opts.IntrospectionClientSecret,
		RequiredScopes:   opts.RequiredScopes,
		Timeout:          overrides.Timeout,
		CacheTTL:         overrides.CacheTTL,
		MaxCacheSize:     overrides.MaxCacheSize,
		HTTPClient:       overrides.HTTPClient,
	})
	if err != nil {
		return nil, err
	}
	var verifier fastmcp.AuthProvider = introspection
	if opts.Resource != "" {
		verifier = &propelAuthAudience{IntrospectionTokenVerifier: introspection, resource: opts.Resource}
	}
	return auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:                   verifier,
		AuthorizationServers:            []string{authURL + "/oauth/2.1"},
		BaseURL:                         opts.BaseURL,
		ScopesSupported:                 opts.ScopesSupported,
		ResourceName:                    opts.ResourceName,
		ResourceDocumentation:           opts.ResourceDocumentation,
		AuthorizationServerMetadataURLs: []string{authURL + "/.well-known/oauth-authorization-server/oauth/2.1"},
		AuthorizationServerName:         "PropelAuth",
	})
}

// propelAuthAudience refuses a token whose aud is not exactly the
// resource, as Python compares it: a list naming it does not match.
type propelAuthAudience struct {
	*auth.IntrospectionTokenVerifier
	resource string
}

// VerifyToken introspects token and checks its audience.
func (v *propelAuthAudience) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.IntrospectionTokenVerifier.VerifyToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if aud, _ := verified.Claims["aud"].(string); aud != v.resource {
		return nil, fmt.Errorf("%w: the token's audience %v is not %s", fastmcp.ErrInvalidToken, verified.Claims["aud"], v.resource)
	}
	return verified, nil
}
