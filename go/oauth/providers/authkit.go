package providers

import (
	"log/slog"
	"net/http"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// AuthKitOptions configure [NewAuthKit].
type AuthKitOptions struct {
	// Domain is the AuthKit domain, such as
	// https://your-app.authkit.app. Required.
	Domain string
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// ResourceBaseURL, when set, is the base of the resource URL that
	// protected resource metadata advertises, and that tokens must name,
	// in place of BaseURL.
	ResourceBaseURL string
	// RequiredScopes are the scopes every token must grant.
	RequiredScopes []string
	// ScopesSupported are the scopes protected resource metadata
	// advertises, by default RequiredScopes.
	ScopesSupported []string
	// ResourceName and ResourceDocumentation describe the server in
	// protected resource metadata.
	ResourceName          string
	ResourceDocumentation string
	// TokenVerifier, when set, verifies tokens in place of a
	// [auth.JWTVerifier] for the domain's JWKS and issuer, and its
	// audience is the caller's to set.
	TokenVerifier fastmcp.AuthProvider
	// HTTPClient fetches the JWKS and AuthKit's authorization server
	// metadata. Nil means the defaults of package auth.
	HTTPClient *http.Client
	// Logger receives the provider's messages. Nil means slog.Default().
	Logger *slog.Logger
}

// NewAuthKit returns a provider for WorkOS AuthKit, which registers MCP
// clients itself with dynamic client registration, and serves AuthKit's
// authorization server metadata at
// /.well-known/oauth-authorization-server: Python FastMCP's
// AuthKitProvider. Its default verifier accepts only tokens whose audience
// is the server's resource URL, so turn on resource indicators in the
// WorkOS dashboard and list that URL there.
func NewAuthKit(opts AuthKitOptions) (*AudienceBoundProvider, error) {
	if err := requireField("AuthKit", "a Domain", opts.Domain); err != nil {
		return nil, err
	}
	domain := strings.TrimSuffix(opts.Domain, "/")
	verifier := opts.TokenVerifier
	var bound *remoteAudienceVerifier
	if verifier == nil {
		// The audience is checked once Routes binds it, so the verifier's
		// warning about a missing audience does not apply.
		bound = &remoteAudienceVerifier{AuthProvider: must.Value(auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:        domain + "/oauth2/jwks",
			Issuer:         []string{domain},
			Algorithm:      "RS256",
			RequiredScopes: opts.RequiredScopes,
			HTTPClient:     opts.HTTPClient,
			Logger:         slog.New(slog.DiscardHandler),
		}))}
		verifier = bound
	}
	return newAudienceBoundProvider(auth.RemoteAuthOptions{
		TokenVerifier:                   verifier,
		AuthorizationServers:            []string{domain},
		BaseURL:                         strings.TrimSuffix(opts.BaseURL, "/"),
		ResourceBaseURL:                 opts.ResourceBaseURL,
		ScopesSupported:                 opts.ScopesSupported,
		RequiredScopes:                  opts.RequiredScopes,
		ResourceName:                    opts.ResourceName,
		ResourceDocumentation:           opts.ResourceDocumentation,
		AuthorizationServerMetadataURLs: []string{domain + "/.well-known/oauth-authorization-server"},
		AuthorizationServerName:         "AuthKit",
		HTTPClient:                      opts.HTTPClient,
		Logger:                          opts.Logger,
	}, bound, "AuthKit", opts.Logger)
}
