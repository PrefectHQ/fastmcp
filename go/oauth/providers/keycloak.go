package providers

import (
	"log/slog"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// KeycloakOptions configure [NewKeycloak].
type KeycloakOptions struct {
	// RealmURL is the Keycloak realm, such as
	// https://keycloak.example.com/realms/myrealm. Required.
	RealmURL string
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// RequiredScopes are the scopes every token must grant. Nil means
	// openid for the default verifier, which makes Keycloak put the sub
	// claim in its access tokens, and the verifier's own for a
	// TokenVerifier.
	RequiredScopes []string
	// Audience lists the audiences the default verifier accepts. Set it
	// in production.
	Audience []string
	// TokenVerifier, when set, verifies tokens in place of a
	// [auth.JWTVerifier] for the realm's JWKS and issuer.
	TokenVerifier fastmcp.AuthProvider
	// Logger receives the default verifier's warnings. Nil means
	// slog.Default().
	Logger *slog.Logger
}

// NewKeycloak returns an [auth.RemoteAuthProvider] for a Keycloak realm,
// which registers MCP clients itself, with dynamic client registration or
// client ID metadata documents: Python FastMCP's KeycloakAuthProvider. It
// needs Keycloak 26.6.0 or later.
func NewKeycloak(opts KeycloakOptions) (*auth.RemoteAuthProvider, error) {
	if err := requireField("Keycloak", "a RealmURL", opts.RealmURL); err != nil {
		return nil, err
	}
	realm := strings.TrimSuffix(opts.RealmURL, "/")
	verifier := opts.TokenVerifier
	if verifier == nil {
		scopes := opts.RequiredScopes
		if scopes == nil {
			scopes = []string{"openid"}
		}
		// A JWKS URI and RS256 are options NewJWTVerifier always accepts.
		verifier = must.Value(auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:        realm + "/protocol/openid-connect/certs",
			Issuer:         []string{realm},
			Algorithm:      "RS256",
			RequiredScopes: scopes,
			Audience:       opts.Audience,
			Logger:         opts.Logger,
		}))
	}
	return auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        verifier,
		AuthorizationServers: []string{realm},
		BaseURL:              strings.TrimSuffix(opts.BaseURL, "/"),
		// Only scopes given apply to a custom verifier; the openid default
		// belongs to the default verifier.
		RequiredScopes: opts.RequiredScopes,
	})
}
