package providers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// awsCognitoDefaultRegion is Python FastMCP's default aws_region.
const awsCognitoDefaultRegion = "eu-central-1"

// AWSCognitoVerifierOptions configure an [AWSCognitoTokenVerifier].
type AWSCognitoVerifierOptions struct {
	// JWT configures the signature, issuer, algorithm, and scope checks:
	// the user pool's JWKSURI and Issuer. Its Audience is not used, since
	// Cognito access tokens carry no aud claim; ClientIDs takes its place.
	JWT auth.JWTOptions
	// ClientIDs lists the app client IDs of which a token's client_id
	// claim must name one. Empty skips the check, so a token issued to any
	// app client of the pool passes.
	ClientIDs []string
}

// An AWSCognitoTokenVerifier verifies the access tokens of an AWS Cognito
// user pool: Python FastMCP's AWSCognitoTokenVerifier. Cognito access
// tokens name their app client in client_id in place of aud, so it checks
// client_id, and keeps only the claims sub, username, and cognito:groups.
type AWSCognitoTokenVerifier struct {
	fastmcp.BaseAuthProvider
	jwt       *auth.JWTVerifier
	clientIDs []string
}

// NewAWSCognitoTokenVerifier returns a verifier for opts, or the error
// [auth.NewJWTVerifier] returns for opts.JWT.
func NewAWSCognitoTokenVerifier(opts AWSCognitoVerifierOptions) (*AWSCognitoTokenVerifier, error) {
	jwtOpts := opts.JWT
	jwtOpts.Audience = nil
	if len(opts.ClientIDs) > 0 {
		// The verifier's warning about a missing audience would be wrong
		// here, since client_id stands in for it.
		jwtOpts.Logger = slog.New(slog.DiscardHandler)
	}
	jwt, err := auth.NewJWTVerifier(jwtOpts)
	if err != nil {
		return nil, err
	}
	return &AWSCognitoTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: opts.JWT.BaseURL, Scopes: opts.JWT.RequiredScopes},
		jwt:              jwt,
		clientIDs:        opts.ClientIDs,
	}, nil
}

// VerifyToken verifies token as a JWT, then checks its client_id. The
// verified token's claims are only sub, username, and cognito:groups,
// which is an empty list when the token has none.
func (v *AWSCognitoTokenVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.jwt.VerifyToken(ctx, token)
	if err != nil {
		return nil, err
	}
	clientID, _ := verified.Claims["client_id"].(string)
	if len(v.clientIDs) > 0 && !slices.Contains(v.clientIDs, clientID) {
		return nil, fmt.Errorf("%w: the token's client_id is not an accepted Cognito app client", fastmcp.ErrInvalidToken)
	}
	groups, ok := verified.Claims["cognito:groups"]
	if !ok {
		groups = []any{}
	}
	verified.Claims = map[string]any{
		"sub":            verified.Claims["sub"],
		"username":       verified.Claims["username"],
		"cognito:groups": groups,
	}
	return verified, nil
}

// AWSCognitoOptions configure [NewAWSCognito].
type AWSCognitoOptions struct {
	// UserPoolID is the Cognito user pool, such as eu-central-1_XXXXXXXXX.
	// Required unless ConfigURL is set.
	UserPoolID string
	// Region is the AWS region of the user pool, by default eu-central-1.
	Region string
	// ConfigURL, when set, is the discovery document's URL in place of
	// https://cognito-idp.<Region>.amazonaws.com/<UserPoolID>/.well-known/openid-configuration,
	// such as a stand-in for the user pool in tests.
	ConfigURL string
	// RequiredScopes are the scopes every token must grant, by default
	// openid.
	RequiredScopes []string
	// Discovery configures the fetch of the discovery document.
	Discovery oauth.DiscoveryOptions
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the Cognito app client's, and BaseURL is
	// required. TokenVerifier defaults to an [AWSCognitoTokenVerifier]
	// that accepts tokens issued to UpstreamClientID.
	Proxy oauth.ProxyOptions
}

// NewAWSCognito fetches the Cognito user pool's discovery document and
// returns an [oauth.OIDCProxy] in front of it: Python FastMCP's
// AWSCognitoProvider. The Cognito app client must list the proxy's
// callback, BaseURL followed by RedirectPath, as an allowed callback URL.
func NewAWSCognito(ctx context.Context, opts AWSCognitoOptions) (*oauth.OIDCProxy, error) {
	configURL := opts.ConfigURL
	if configURL == "" {
		if err := requireField("AWS Cognito", "a UserPoolID", opts.UserPoolID); err != nil {
			return nil, err
		}
		region := opts.Region
		if region == "" {
			region = awsCognitoDefaultRegion
		}
		configURL = "https://cognito-idp." + region + ".amazonaws.com/" + opts.UserPoolID + "/.well-known/openid-configuration"
	}
	oidc := oauth.OIDCProxyOptions{
		ConfigURL: configURL,
		Discovery: opts.Discovery,
		Proxy:     opts.Proxy,
	}
	if opts.Proxy.TokenVerifier == nil {
		oidc.Algorithm = "RS256"
		oidc.RequiredScopes = opts.RequiredScopes
		if oidc.RequiredScopes == nil {
			oidc.RequiredScopes = []string{"openid"}
		}
		clientID := opts.Proxy.UpstreamClientID
		oidc.NewTokenVerifier = func(config *oauth.OIDCConfiguration, jwtOpts auth.JWTOptions) (oauth.TokenVerifier, error) {
			// A verifier for the issuer "" would accept exactly the tokens
			// that name none, as package oauth's default verifier refuses
			// to.
			if config.Issuer == "" {
				return nil, errors.New("providers: the AWS Cognito discovery document names no issuer to verify tokens against")
			}
			return NewAWSCognitoTokenVerifier(AWSCognitoVerifierOptions{JWT: jwtOpts, ClientIDs: []string{clientID}})
		}
	}
	return oauth.NewOIDCProxy(ctx, oidc)
}
