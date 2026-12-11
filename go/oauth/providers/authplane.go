package providers

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// AuthplaneOptions configure [NewAuthplane].
type AuthplaneOptions struct {
	// Issuer is the Authplane authorization server, such as
	// https://auth.example.com: the iss of its tokens and the root of its
	// metadata. Required.
	Issuer string
	// BaseURL is the server's public URL. Required.
	BaseURL string
	// ResourceBaseURL, when set, is the base of the resource URL that
	// protected resource metadata advertises, and that tokens must name,
	// in place of BaseURL.
	ResourceBaseURL string
	// RequiredScopes are the scopes every token must grant, by default
	// none, which leaves the checks to each tool.
	RequiredScopes []string
	// ScopesSupported are the scopes protected resource metadata
	// advertises, by default RequiredScopes.
	ScopesSupported []string
	// Audience, when set, lists the audiences the default verifier accepts
	// in place of the resource URL Authplane binds tokens to. Set it only
	// when the deployment overrides resource indicators.
	Audience []string
	// Algorithm is the algorithm Authplane signs with: ES256, its default
	// and this one's, or RS256, the only two it can use.
	Algorithm string
	// ResourceName and ResourceDocumentation describe the server in
	// protected resource metadata.
	ResourceName          string
	ResourceDocumentation string
	// TokenVerifier, when set, verifies tokens in place of the default
	// verifier, and its algorithm, audience, and handling of DPoP-bound
	// tokens are the caller's to set.
	TokenVerifier fastmcp.AuthProvider
	// HTTPClient fetches the JWKS. Nil means the defaults of package auth.
	HTTPClient *http.Client
	// Logger receives the provider's messages. Nil means slog.Default().
	Logger *slog.Logger
}

// NewAuthplane returns a provider for Authplane, a self-hosted OAuth 2.1
// authorization server for MCP that registers clients itself: Python
// FastMCP's AuthplaneAuthProvider. Its default verifier accepts only
// tokens whose audience is the server's resource URL, which is what
// Authplane binds each token to, unless Audience is set.
//
// The default verifier refuses a DPoP-bound token, one with a cnf claim
// (RFC 9449): the server sees only the bearer token, not the DPoP proof,
// so accepting one would let a stolen token be replayed from anywhere.
func NewAuthplane(opts AuthplaneOptions) (*AudienceBoundProvider, error) {
	if err := requireField("Authplane", "an Issuer", opts.Issuer); err != nil {
		return nil, err
	}
	issuer := strings.TrimSuffix(opts.Issuer, "/")
	logger := cmp.Or(opts.Logger, slog.Default())
	required := opts.RequiredScopes
	if required == nil {
		required = []string{}
	}
	scopesSupported := opts.ScopesSupported
	if scopesSupported == nil && len(required) > 0 {
		scopesSupported = required
	}
	verifier := opts.TokenVerifier
	var bound *remoteAudienceVerifier
	if verifier == nil {
		algorithm := cmp.Or(opts.Algorithm, "ES256")
		if algorithm != "ES256" && algorithm != "RS256" {
			return nil, fmt.Errorf("providers: unsupported signing algorithm %q; Authplane signs access tokens only with ES256 or RS256", algorithm)
		}
		jwtLogger := logger
		if opts.Audience == nil {
			// The audience is checked once Routes binds it, so the
			// verifier's warning about a missing audience does not apply.
			jwtLogger = slog.New(slog.DiscardHandler)
		}
		// A JWKS URI with ES256 or RS256 always makes a verifier.
		verifier = &authplaneBearerOnly{JWTVerifier: must.Value(auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:        issuer + "/.well-known/jwks.json",
			Issuer:         []string{issuer},
			Algorithm:      algorithm,
			RequiredScopes: required,
			Audience:       opts.Audience,
			HTTPClient:     opts.HTTPClient,
			Logger:         jwtLogger,
		})), logger: logger}
		if opts.Audience == nil {
			bound = &remoteAudienceVerifier{AuthProvider: verifier}
			verifier = bound
		}
	}
	return newAudienceBoundProvider(auth.RemoteAuthOptions{
		TokenVerifier:         verifier,
		AuthorizationServers:  []string{issuer},
		BaseURL:               strings.TrimSuffix(opts.BaseURL, "/"),
		ResourceBaseURL:       opts.ResourceBaseURL,
		ScopesSupported:       scopesSupported,
		RequiredScopes:        opts.RequiredScopes,
		ResourceName:          opts.ResourceName,
		ResourceDocumentation: opts.ResourceDocumentation,
	}, bound, "Authplane", logger)
}

// authplaneBearerOnly refuses DPoP-bound tokens, which carry a cnf claim
// and are safe to accept only with a verified DPoP proof, which a bearer
// token verifier never sees.
type authplaneBearerOnly struct {
	*auth.JWTVerifier
	logger *slog.Logger
}

// VerifyToken verifies token and refuses it when it has a cnf claim.
func (v *authplaneBearerOnly) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.JWTVerifier.VerifyToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if _, bound := verified.Claims["cnf"]; bound {
		v.logger.Warn("Authplane: rejecting DPoP-bound token (cnf present). This provider validates bearer tokens only; use authplane-fastmcp for DPoP proof verification.")
		return nil, fmt.Errorf("%w: the token is DPoP-bound", fastmcp.ErrInvalidToken)
	}
	return verified, nil
}
