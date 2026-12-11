package providers

import (
	"log/slog"
	"net/http"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// ScalekitOptions configure [NewScalekit].
type ScalekitOptions struct {
	// EnvironmentURL is the Scalekit environment, such as
	// https://your-env.scalekit.com. Required.
	EnvironmentURL string
	// ResourceID is the ID of the MCP server registered in Scalekit, which
	// its tokens name as their audience. Required.
	ResourceID string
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
	// TokenVerifier, when set, verifies tokens in place of a
	// [auth.JWTVerifier] for the environment's keys.
	TokenVerifier fastmcp.AuthProvider
	// HTTPClient fetches the JWKS and Scalekit's authorization server
	// metadata. Nil means the defaults of package auth.
	HTTPClient *http.Client
	// Logger receives the provider's warnings. Nil means slog.Default().
	Logger *slog.Logger
}

// NewScalekit returns an [auth.RemoteAuthProvider] for a Scalekit
// environment, which registers MCP clients itself, and serves the MCP
// server's authorization server metadata at
// /.well-known/oauth-authorization-server: Python FastMCP's
// ScalekitProvider. Its default verifier accepts tokens whose issuer is
// the environment, or the MCP server's resource under it, since Scalekit
// is moving its tokens from the first to the second.
func NewScalekit(opts ScalekitOptions) (*auth.RemoteAuthProvider, error) {
	if err := requireField("Scalekit", "an EnvironmentURL", opts.EnvironmentURL); err != nil {
		return nil, err
	}
	if err := requireField("Scalekit", "a ResourceID", opts.ResourceID); err != nil {
		return nil, err
	}
	environment := strings.TrimSuffix(opts.EnvironmentURL, "/")
	resource := environment + "/resources/" + opts.ResourceID
	verifier := opts.TokenVerifier
	if verifier == nil {
		// A JWKS URI and RS256 always make a verifier.
		verifier = must.Value(auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:        environment + "/keys",
			Issuer:         []string{environment, resource},
			Algorithm:      "RS256",
			Audience:       []string{opts.ResourceID},
			RequiredScopes: opts.RequiredScopes,
			HTTPClient:     opts.HTTPClient,
			Logger:         opts.Logger,
		}))
	}
	return auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:                   verifier,
		AuthorizationServers:            []string{resource},
		BaseURL:                         opts.BaseURL,
		ScopesSupported:                 opts.ScopesSupported,
		RequiredScopes:                  opts.RequiredScopes,
		ResourceName:                    opts.ResourceName,
		ResourceDocumentation:           opts.ResourceDocumentation,
		AuthorizationServerMetadataURLs: []string{environment + "/.well-known/oauth-authorization-server/resources/" + opts.ResourceID},
		AuthorizationServerName:         "Scalekit",
		HTTPClient:                      opts.HTTPClient,
		Logger:                          opts.Logger,
	})
}
