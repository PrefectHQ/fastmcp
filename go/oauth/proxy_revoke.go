package oauth

import (
	"context"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// LoadAccessToken returns the token for the authorization server's own
// use. For the token endpoint it is the token swap of
// [Proxy.VerifyToken]. For revocation it is the proxy's token
// itself, owned by the client the proxy issued it to, which the upstream
// verifier's answer does not name: Python FastMCP's RevocationProvider.
func (b *proxyBackend) LoadAccessToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if !b.revocation {
		return b.p.loadAccessToken(ctx, token)
	}
	claims, ok := b.p.ownTokenClaims(token, tokenUseAccess)
	if !ok {
		return nil, nil
	}
	clientID, _ := claims["client_id"].(string)
	return &fastmcp.VerifiedToken{Token: token, ClientID: clientID, Claims: claims}, nil
}

// ownTokenClaims returns the claims of a token the proxy issued for use,
// when it names a client.
func (p *Proxy) ownTokenClaims(token, use string) (map[string]any, bool) {
	issuer := p.jwt()
	if issuer == nil {
		return nil, false
	}
	claims, err := issuer.verify(token, use)
	if err != nil {
		return nil, false
	}
	clientID, _ := claims["client_id"].(string)
	return claims, clientID != ""
}

// RevokeAccessToken revokes the upstream access token, when it still
// verifies, and retires the proxy's token. A grant's tokens all point at
// one upstream record, which a refresh rewrites, so revoking only
// upstream would let this token verify again against the next upstream
// token.
func (b *proxyBackend) RevokeAccessToken(ctx context.Context, token *fastmcp.VerifiedToken) error {
	p := b.p
	if token.Claims["fastmcp_grant"] == idJAGGrant {
		return p.revokeIdentityToken(ctx, token.Claims)
	}
	upstream, err := p.loadAccessToken(ctx, token.Token)
	if err != nil {
		// The upstream verifier could not tell; the token is retired all
		// the same.
		upstream = nil
	}
	jti, _ := token.Claims["jti"].(string)
	if _, err := p.jtis.Delete(ctx, jti); err != nil {
		return err
	}
	if upstream != nil {
		p.revokeUpstream(ctx, upstream.Token)
	}
	return nil
}

// loadSignedRefreshToken returns a refresh token the proxy signed for
// client, whatever a concurrent rotation or an interrupted
// revocation has done to its records, so its grant still ends.
func (b *proxyBackend) loadSignedRefreshToken(client *Client, token string) *RefreshToken {
	claims, ok := b.p.ownTokenClaims(token, tokenUseRefresh)
	if !ok || claims["client_id"] != client.ClientID {
		return nil
	}
	loaded := &RefreshToken{Token: token, ClientID: client.ClientID, Scopes: parseScopes(claims["scope"])}
	if exp, ok := claims["exp"].(float64); ok {
		loaded.ExpiresAt = time.Unix(int64(exp), 0)
	}
	return loaded
}

// RevokeRefreshToken ends the refresh token's grant, so the access tokens
// issued with it stop working too (RFC 7009 section 2.1), after asking
// the upstream provider to revoke its refresh token. The grant is ended
// before the token's record is deleted, so a revocation interrupted by a
// store failure can be finished by a retry.
func (b *proxyBackend) RevokeRefreshToken(ctx context.Context, token *RefreshToken) error {
	if err := b.p.revokeRefreshGrant(ctx, token.Token); err != nil {
		return err
	}
	_, err := b.p.refreshTokens.Delete(ctx, hashed(token.Token))
	return err
}

// revokeRefreshGrant ends the grant a refresh token names in its signed
// grant claim, or, for a token without one, the grant its jti maps to.
func (p *Proxy) revokeRefreshGrant(ctx context.Context, token string) error {
	claims, ok := p.ownTokenClaims(token, tokenUseRefresh)
	if !ok {
		return nil
	}
	jti, _ := claims["jti"].(string)
	grantID, _ := claims["grant"].(string)
	if grantID == "" {
		mapping, found, err := p.jtis.Get(ctx, jti)
		if err != nil || !found {
			return err
		}
		grantID = mapping.UpstreamTokenID
	}
	set, found, err := p.upstreamTokens.Get(ctx, grantID)
	if err != nil {
		return err
	}
	if found && set.RefreshToken != nil {
		p.revokeUpstream(ctx, *set.RefreshToken)
	}
	if err = p.endGrant(ctx, grantID); err != nil {
		return err
	}
	_, err = p.jtis.Delete(ctx, jti)
	return err
}

// revokeUpstream asks the upstream provider to revoke a token, when it
// has a revocation endpoint. It is best effort: a failure is logged.
func (p *Proxy) revokeUpstream(ctx context.Context, token string) {
	if p.opts.UpstreamRevocationEndpoint == "" {
		return
	}
	if err := p.upstream.revoke(ctx, p.opts.UpstreamRevocationEndpoint, token); err != nil {
		p.logger.Warn("Failed to revoke token with upstream server", "error", err)
	}
}
