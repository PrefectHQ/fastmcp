package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// An Auth0JWTVerifier verifies Auth0 access tokens: a [auth.JWTVerifier]
// whose scopes also include the permissions claim, where Auth0's
// rfc9068_profile_authz token dialect puts an API's permissions. It is
// Python FastMCP's Auth0JWTVerifier. The required scopes may be scopes or
// permissions.
type Auth0JWTVerifier struct {
	fastmcp.BaseAuthProvider
	jwt *auth.JWTVerifier
}

// NewAuth0JWTVerifier returns a verifier for opts, or the error
// [auth.NewJWTVerifier] returns for them.
func NewAuth0JWTVerifier(opts auth.JWTOptions) (*Auth0JWTVerifier, error) {
	required := opts.RequiredScopes
	// The JWT verifier would check the required scopes against the scope
	// claim alone, before the permissions are added.
	opts.RequiredScopes = nil
	jwt, err := auth.NewJWTVerifier(opts)
	if err != nil {
		return nil, err
	}
	return &Auth0JWTVerifier{BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: opts.BaseURL, Scopes: required}, jwt: jwt}, nil
}

// VerifyToken verifies token as a JWT, adds its permissions to its scopes,
// and checks the required scopes against both.
func (v *Auth0JWTVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.jwt.VerifyToken(ctx, token)
	if err != nil {
		return nil, err
	}
	switch permissions := verified.Claims["permissions"].(type) {
	case string:
		verified.Scopes = append(verified.Scopes, strings.Fields(permissions)...)
	case []any:
		for _, p := range permissions {
			verified.Scopes = append(verified.Scopes, auth0PermissionText(p))
		}
	}
	if !hasScopes(verified.Scopes, v.Scopes) {
		return nil, fmt.Errorf("%w: the token lacks a required scope or permission", fastmcp.ErrInvalidToken)
	}
	return verified, nil
}

// auth0PermissionText returns a permission as Python's str writes it.
func auth0PermissionText(p any) string {
	switch v := p.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "True"
		}
		return "False"
	case nil:
		return "None"
	}
	return fmt.Sprint(p)
}

// Auth0MCPOptions configure [NewAuth0MCP].
type Auth0MCPOptions struct {
	// ConfigURL is the Auth0 tenant's discovery document, such as
	// https://your-tenant.us.auth0.com/.well-known/openid-configuration.
	// Required.
	ConfigURL string
	// Discovery configures the fetch of the discovery document.
	Discovery oauth.DiscoveryOptions
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// ResourceBaseURL, when set, is the base of the resource URL that
	// protected resource metadata advertises, and that tokens must name,
	// in place of BaseURL.
	ResourceBaseURL string
	// RequiredScopes are the scopes or permissions every token must grant.
	RequiredScopes []string
	// ScopesSupported are the scopes protected resource metadata
	// advertises, by default RequiredScopes.
	ScopesSupported []string
	// ResourceName and ResourceDocumentation describe the server in
	// protected resource metadata.
	ResourceName          string
	ResourceDocumentation string
	// TokenVerifier, when set, verifies tokens in place of an
	// [Auth0JWTVerifier] for the tenant, and its audience is the caller's
	// to set.
	TokenVerifier fastmcp.AuthProvider
	// HTTPClient fetches the JWKS and the tenant's authorization server
	// metadata. Nil means the defaults of package auth.
	HTTPClient *http.Client
	// Logger receives the provider's messages. Nil means slog.Default().
	Logger *slog.Logger
}

// NewAuth0MCP fetches the Auth0 tenant's discovery document and returns a
// provider for Auth0's Auth for MCP, where Auth0 registers the MCP clients
// with dynamic client registration or client ID metadata documents: Python
// FastMCP's Auth0MCPProvider. It serves the tenant's authorization server
// metadata at /.well-known/oauth-authorization-server.
//
// Its default verifier accepts only tokens whose audience is the server's
// resource URL, so in Auth0, turn on the Resource Parameter Compatibility
// Profile and create an API whose identifier is that URL.
func NewAuth0MCP(ctx context.Context, opts Auth0MCPOptions) (*AudienceBoundProvider, error) {
	if err := requireField("Auth0 MCP", "a ConfigURL", opts.ConfigURL); err != nil {
		return nil, err
	}
	config, err := oauth.FetchOIDCConfiguration(ctx, opts.ConfigURL, opts.Discovery)
	if err != nil {
		return nil, err
	}
	issuer := strings.TrimSuffix(config.Issuer, "/")
	verifier := opts.TokenVerifier
	var bound *remoteAudienceVerifier
	if verifier == nil {
		if config.Issuer == "" || config.JWKSURI == "" {
			return nil, errors.New("providers: the Auth0 discovery document names no issuer or JWKS URI to verify tokens with")
		}
		// A JWKS URI and RS256 always make a verifier.
		jwt := must.Value(NewAuth0JWTVerifier(auth.JWTOptions{
			JWKSURI:        config.JWKSURI,
			Issuer:         []string{config.Issuer},
			Algorithm:      "RS256",
			RequiredScopes: opts.RequiredScopes,
			HTTPClient:     opts.HTTPClient,
			// The audience is checked once Routes binds it, so the
			// verifier's warning about a missing audience does not apply.
			Logger: slog.New(slog.DiscardHandler),
		}))
		bound = &remoteAudienceVerifier{AuthProvider: jwt}
		verifier = bound
	}
	return newAudienceBoundProvider(auth.RemoteAuthOptions{
		TokenVerifier:                   verifier,
		AuthorizationServers:            []string{issuer},
		BaseURL:                         strings.TrimSuffix(opts.BaseURL, "/"),
		ResourceBaseURL:                 opts.ResourceBaseURL,
		ScopesSupported:                 opts.ScopesSupported,
		RequiredScopes:                  opts.RequiredScopes,
		ResourceName:                    opts.ResourceName,
		ResourceDocumentation:           opts.ResourceDocumentation,
		AuthorizationServerMetadataURLs: []string{issuer + "/.well-known/oauth-authorization-server"},
		AuthorizationServerName:         "Auth0",
		HTTPClient:                      opts.HTTPClient,
		Logger:                          opts.Logger,
	}, bound, "Auth0", opts.Logger)
}
