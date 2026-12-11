package providers

import (
	"cmp"
	"log/slog"
	"net/http"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// SupabaseOptions configure [NewSupabase].
type SupabaseOptions struct {
	// ProjectURL is the Supabase project, such as
	// https://abc123.supabase.co. Required.
	ProjectURL string
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// AuthRoute is Supabase Auth's path under ProjectURL, by default
	// /auth/v1. Set it for a self-hosted Supabase Auth on another route.
	AuthRoute string
	// Algorithm is the algorithm Supabase Auth signs with, as its JWT
	// settings say: ES256, the default, or RS256.
	Algorithm string
	// RequiredScopes are the scopes every token must grant. Supabase
	// authorizes with row level security, so there are none by default.
	RequiredScopes []string
	// ScopesSupported are the scopes protected resource metadata
	// advertises, by default RequiredScopes.
	ScopesSupported []string
	// ResourceName and ResourceDocumentation describe the server in
	// protected resource metadata.
	ResourceName          string
	ResourceDocumentation string
	// TokenVerifier, when set, verifies tokens in place of a
	// [auth.JWTVerifier] for the project's JWKS, its issuer, and the
	// audience authenticated.
	TokenVerifier fastmcp.AuthProvider
	// HTTPClient fetches the JWKS and Supabase's authorization server
	// metadata. Nil means the defaults of package auth.
	HTTPClient *http.Client
	// Logger receives the provider's warnings. Nil means slog.Default().
	Logger *slog.Logger
}

// NewSupabase returns an [auth.RemoteAuthProvider] for Supabase Auth,
// which registers MCP clients itself, and serves Supabase's authorization
// server metadata at /.well-known/oauth-authorization-server: Python
// FastMCP's SupabaseProvider.
//
// Supabase Auth does not support RFC 8707 resource indicators, so its
// tokens name the audience authenticated, not this server, and a token
// for another server on the same project passes. NewSupabase warns about
// it when it builds the verifier.
func NewSupabase(opts SupabaseOptions) (*auth.RemoteAuthProvider, error) {
	if err := requireField("Supabase", "a ProjectURL", opts.ProjectURL); err != nil {
		return nil, err
	}
	route := strings.Trim(cmp.Or(opts.AuthRoute, "/auth/v1"), "/")
	issuer := strings.TrimSuffix(opts.ProjectURL, "/") + "/" + route
	logger := cmp.Or(opts.Logger, slog.Default())
	verifier := opts.TokenVerifier
	if verifier == nil {
		logger.Warn("SupabaseProvider cannot validate token audience for the specific resource " +
			"because Supabase Auth does not support RFC 8707 resource indicators. " +
			"This may leave the server vulnerable to cross-server token replay.")
		jwt, err := auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:        issuer + "/.well-known/jwks.json",
			Issuer:         []string{issuer},
			Algorithm:      cmp.Or(opts.Algorithm, "ES256"),
			Audience:       []string{"authenticated"},
			RequiredScopes: opts.RequiredScopes,
			HTTPClient:     opts.HTTPClient,
			Logger:         logger,
		})
		if err != nil {
			return nil, err
		}
		verifier = jwt
	}
	return auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:                   verifier,
		AuthorizationServers:            []string{issuer},
		BaseURL:                         strings.TrimSuffix(opts.BaseURL, "/"),
		ScopesSupported:                 opts.ScopesSupported,
		RequiredScopes:                  opts.RequiredScopes,
		ResourceName:                    opts.ResourceName,
		ResourceDocumentation:           opts.ResourceDocumentation,
		AuthorizationServerMetadataURLs: []string{issuer + "/.well-known/oauth-authorization-server"},
		AuthorizationServerName:         "Supabase",
		HTTPClient:                      opts.HTTPClient,
		Logger:                          logger,
	})
}
