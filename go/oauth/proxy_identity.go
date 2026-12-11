package oauth

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// ExchangeIdentityAssertion issues a short-lived access token for the
// user an ID-JAG names, Python FastMCP's exchange_identity_assertion. The
// token carries the subject itself and names no upstream grant, and
// there is no refresh token: the client presents a fresh assertion.
//
// The scopes are the assertion's, which include RequiredScopes. A scope in the request is not covered by the assertion's signature, so
// it can only narrow them, and never drops a required scope.
func (b *proxyBackend) ExchangeIdentityAssertion(ctx context.Context, client *Client, params IdentityAssertionParams) (*Token, error) {
	p := b.p
	issuer := p.jwt()
	if issuer == nil {
		return nil, errNoRoutes
	}
	claims, err := p.assertions.validate(ctx, params.Assertion, client.ClientID, issuer.audience)
	if errors.Is(err, errAssertion) {
		p.logger.Info("ID-JAG rejected", "error", err)
		return nil, &TokenError{Code: "invalid_grant", Description: "Invalid identity assertion"}
	}
	if err != nil {
		return nil, err
	}
	config := p.opts.IdentityAssertion
	granted := assertionScopes(claims)
	// A trusted issuer still cannot grant a scope the proxy does not
	// offer.
	if valid := p.opts.ValidScopes; valid != nil {
		granted = slices.DeleteFunc(granted, func(s string) bool { return !slices.Contains(valid, s) })
	}
	if len(params.Scopes) > 0 {
		granted = slices.DeleteFunc(slices.Clone(granted), func(s string) bool {
			return !slices.Contains(config.RequiredScopes, s) && !slices.Contains(params.Scopes, s)
		})
	}
	if granted == nil {
		granted = []string{}
	}
	expiresIn := int64(config.AccessTokenExpiry / time.Second)
	if expiresIn == 0 {
		expiresIn = int64(defaultIDJAGTokenExpiry / time.Second)
	}
	token, err := issuer.issue(client.ClientID, granted, tokenURLSafe(32), expiresIn, nil, jwt.MapClaims{
		"sub":           claims["sub"],
		"fastmcp_grant": idJAGGrant,
		"assertion_iss": claims["iss"],
	})
	if err == nil {
		err = p.renewRegistration(ctx, client.ClientID)
	}
	if err != nil {
		return nil, err
	}
	return &Token{AccessToken: token, ExpiresIn: int(expiresIn), Scopes: granted}, nil
}

// identityToken verifies an access token issued for an ID-JAG from its
// own claims, unless it was revoked. A proxy that no longer accepts
// assertions refuses it.
func (p *Proxy) identityToken(ctx context.Context, token string, claims jwt.MapClaims) (*fastmcp.VerifiedToken, error) {
	if p.assertions == nil {
		p.logger.Warn("Rejected ID-JAG token: identity assertion is not configured")
		return nil, nil
	}
	jti, _ := claims["jti"].(string)
	_, revoked, err := p.revokedIdentityTokens.Get(ctx, jti)
	if err != nil || revoked {
		return nil, err
	}
	clientID, _ := claims["client_id"].(string)
	subject, _ := claims["sub"].(string)
	exp, _ := claims["exp"].(float64)
	return &fastmcp.VerifiedToken{
		Token:     token,
		ClientID:  clientID,
		Scopes:    parseScopes(claims["scope"]),
		ExpiresAt: time.Unix(int64(exp), 0),
		Resource:  p.jwt().audience,
		Subject:   subject,
		Claims:    claims,
	}, nil
}

// revokeIdentityToken records an access token issued for an ID-JAG as
// revoked until it expires. Its identity provider never saw it, so there
// is nothing to revoke upstream. Python keeps the record in its process;
// the store shares it with every replica.
func (p *Proxy) revokeIdentityToken(ctx context.Context, claims map[string]any) error {
	jti, _ := claims["jti"].(string)
	exp, _ := claims["exp"].(float64)
	ttl := max(time.Unix(int64(exp), 0).Sub(p.opts.Now()), time.Second)
	return p.revokedIdentityTokens.Put(ctx, jti, exp, ttl)
}
