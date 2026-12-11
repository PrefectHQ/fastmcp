package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// LoadAuthorizationCode returns the proxy's code when this proxy issued
// it to client and it has not expired, and deletes an expired one.
func (b *proxyBackend) LoadAuthorizationCode(ctx context.Context, client *Client, code string) (*AuthorizationCode, error) {
	p := b.p
	record, ok, err := p.codes.Get(ctx, code)
	if err != nil || !ok {
		return nil, err
	}
	if pyTime(p.opts.Now()) > record.ExpiresAt {
		_, err := p.codes.Delete(ctx, code)
		return nil, err
	}
	if record.ClientID != client.ClientID {
		return nil, nil
	}
	if record.Issuer != "" && record.Issuer != p.Issuer() || record.Resource != "" && !p.acceptsResource(record.Resource) {
		return nil, nil
	}
	loaded := &AuthorizationCode{
		Code:     code,
		Scopes:   record.Scopes,
		ClientID: record.ClientID,
		// The token request must repeat the redirect URI, which the
		// authorization request always named or resolved.
		RedirectURI:                   record.RedirectURI,
		RedirectURIProvidedExplicitly: true,
		ExpiresAt:                     fromPyTime(record.ExpiresAt),
	}
	if record.CodeChallenge != nil {
		loaded.CodeChallenge = *record.CodeChallenge
	}
	return loaded, nil
}

// grantLifetimes are the lifetimes, in seconds, of a grant's tokens.
type grantLifetimes struct {
	// upstreamAccess is the upstream access token's.
	upstreamAccess int64
	// access is the proxy's access token's.
	access int64
	// refresh is the refresh tokens', or 0 without an upstream refresh
	// token.
	refresh int64
}

// storeTTL is how long a grant's upstream tokens are kept: until its
// longest-lived token expires, and at least a second.
func (l grantLifetimes) storeTTL() time.Duration {
	return secs(max(l.refresh, l.upstreamAccess, l.access, 1))
}

func secs(n int64) time.Duration { return time.Duration(n) * time.Second }

// maxUpstreamLifetime caps a lifetime an upstream token response gives,
// such as expires_in, in seconds. Ten years is past any real token's, and
// far below the 292 years at which a time.Duration overflows, so a TTL
// computed from it is always positive.
const maxUpstreamLifetime = int64(10 * 365 * 24 * time.Hour / time.Second)

// lifetimeField reads a lifetime in seconds from an upstream token
// response, from 0 to maxUpstreamLifetime. A negative lifetime reads as 0,
// a token that has already expired, so its expiry is not centuries away.
func lifetimeField(m map[string]any, name string) (int64, bool) {
	n, ok := intField(m, name)
	return min(max(n, 0), maxUpstreamLifetime), ok
}

// secondsUntil returns the seconds from now until expiresAt, a stored
// expiry in Unix seconds, at most maxUpstreamLifetime. A Python proxy can
// store an expiry past any time.Duration, since Python's int() has no
// limit.
func secondsUntil(expiresAt float64, now time.Time) int64 {
	return min(saturate(expiresAt-pyTime(now)), maxUpstreamLifetime)
}

// ExchangeAuthorizationCode redeems the proxy's code: it keeps the
// upstream tokens the code holds as a new grant, and issues the client
// the proxy's own tokens, which name the grant by their jti. Only the
// first of several requests that present the same code redeems it.
func (b *proxyBackend) ExchangeAuthorizationCode(ctx context.Context, client *Client, code *AuthorizationCode) (*Token, error) {
	p := b.p
	issuer := p.jwt()
	if issuer == nil {
		return nil, errNoRoutes
	}
	record, ok, err := p.codes.Get(ctx, code.Code)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &TokenError{Code: "invalid_grant", Description: "Authorization code not found"}
	}
	idp := record.IDPTokens
	// A lifetime that is not positive means the upstream access token is
	// already unusable; refuse before using up the code.
	expiresIn, hasExpiresIn := intField(idp, "expires_in")
	if hasExpiresIn && expiresIn <= 0 {
		return nil, &TokenError{Code: "invalid_grant", Description: "Upstream access token has a non-positive expires_in"}
	}
	granted := code.Scopes
	if scope, ok := idp["scope"]; ok {
		granted = parseScopes(scope)
	}
	granted, err = p.translateScopes(granted)
	if err != nil {
		return nil, err
	}
	// Only the request that deletes the code redeems it, even across
	// replicas that share the store.
	consumed, err := p.codes.Delete(ctx, code.Code)
	if err != nil {
		return nil, err
	}
	if !consumed {
		return nil, &TokenError{Code: "invalid_grant", Description: "Authorization code already used"}
	}
	upstreamRefresh, _ := idp["refresh_token"].(string)
	lifetimes := p.codeLifetimes(idp, expiresIn, hasExpiresIn, upstreamRefresh != "")
	now := p.opts.Now()
	set := UpstreamTokenSet{
		UpstreamTokenID: tokenURLSafe(32),
		ExpiresAt:       pyTime(now.Add(secs(lifetimes.upstreamAccess))),
		TokenType:       "Bearer",
		Scope:           scopeString(granted),
		ClientID:        client.ClientID,
		CreatedAt:       pyTime(now),
		RawTokenData:    idp,
	}
	set.AccessToken, _ = idp["access_token"].(string)
	if tokenType, ok := idp["token_type"].(string); ok {
		set.TokenType = tokenType
	}
	if upstreamRefresh != "" {
		set.RefreshToken = &upstreamRefresh
		expiresAt := pyTime(now.Add(secs(lifetimes.refresh)))
		set.RefreshTokenExpiresAt = &expiresAt
	}
	if err = p.upstreamTokens.Put(ctx, set.UpstreamTokenID, set, lifetimes.storeTTL()); err != nil {
		return nil, err
	}
	claims, err := p.extractClaims(ctx, idp)
	if err != nil {
		return nil, err
	}
	tokens, err := p.issueTokens(ctx, issuer, client.ClientID, granted, set.UpstreamTokenID, lifetimes, claims, upstreamRefresh != "")
	if err != nil {
		return nil, err
	}
	return tokens, p.renewRegistration(ctx, client.ClientID)
}

// codeLifetimes works out a new grant's lifetimes from the upstream
// token response, as Python FastMCP does: expires_in when given, else the
// configured fallback, else an hour with a refresh token and a year
// without, since a provider without refresh, such as a GitHub OAuth App,
// issues long-lived tokens.
func (p *Proxy) codeLifetimes(idp map[string]any, expiresIn int64, hasExpiresIn, hasRefresh bool) grantLifetimes {
	switch {
	case hasExpiresIn:
		expiresIn = min(expiresIn, maxUpstreamLifetime)
	case p.opts.FallbackAccessTokenExpiry > 0:
		expiresIn = int64(p.opts.FallbackAccessTokenExpiry / time.Second)
	case hasRefresh:
		expiresIn = int64(defaultAccessTokenExpiry / time.Second)
	default:
		expiresIn = int64(defaultAccessTokenExpiryNoRefresh / time.Second)
	}
	l := grantLifetimes{upstreamAccess: expiresIn, access: expiresIn}
	// The proxy's access token may outlive the upstream one only when the
	// proxy can refresh it.
	if p.opts.AccessTokenExpiry > 0 {
		l.access = int64(p.opts.AccessTokenExpiry / time.Second)
		if !hasRefresh {
			l.access = min(l.access, expiresIn)
		}
	}
	if hasRefresh {
		l.refresh = int64(p.opts.FallbackRefreshTokenExpiry / time.Second)
		if n, ok := lifetimeField(idp, "refresh_expires_in"); ok && n != 0 {
			l.refresh = n
		}
	}
	return l
}

// issueTokens issues the proxy's access token, and a refresh token when
// the grant can refresh, and records which grant each names.
func (p *Proxy) issueTokens(ctx context.Context, issuer *jwtIssuer, clientID string, scopes []string, grantID string, l grantLifetimes, claims map[string]any, withRefresh bool) (*Token, error) {
	now := p.opts.Now()
	accessJTI, refreshJTI := tokenURLSafe(32), tokenURLSafe(32)
	access, err := issuer.accessToken(clientID, scopes, accessJTI, l.access, claims)
	var refresh string
	if err == nil && withRefresh {
		refresh, err = issuer.refreshToken(clientID, scopes, refreshJTI, l.refresh, claims, grantID)
	}
	if err != nil {
		return nil, err
	}
	if err := p.jtis.Put(ctx, accessJTI, jtiMapping{JTI: accessJTI, UpstreamTokenID: grantID, CreatedAt: pyTime(now)}, secs(l.access)); err != nil {
		return nil, err
	}
	tokens := &Token{AccessToken: access, ExpiresIn: int(l.access), Scopes: scopes}
	if !withRefresh {
		return tokens, nil
	}
	if err := p.jtis.Put(ctx, refreshJTI, jtiMapping{JTI: refreshJTI, UpstreamTokenID: grantID, CreatedAt: pyTime(now)}, secs(l.refresh)); err != nil {
		return nil, err
	}
	expiresAt := now.Unix() + l.refresh
	metadata := refreshTokenMetadata{ClientID: clientID, Scopes: scopes, ExpiresAt: &expiresAt, CreatedAt: pyTime(now)}
	if err := p.refreshTokens.Put(ctx, hashed(refresh), metadata, secs(l.refresh)); err != nil {
		return nil, err
	}
	tokens.RefreshToken = refresh
	return tokens, nil
}

// LoadRefreshToken returns the refresh token when the proxy issued it to
// client and has not rotated or revoked it. A rotated token presented
// again ends its grant. For revocation it returns any refresh token the
// proxy signed for client.
func (b *proxyBackend) LoadRefreshToken(ctx context.Context, client *Client, token string) (*RefreshToken, error) {
	if b.revocation {
		return b.loadSignedRefreshToken(client, token), nil
	}
	p := b.p
	key := hashed(token)
	metadata, ok, err := p.refreshTokens.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, p.endGrantOnReuse(ctx, client, key)
	}
	if metadata.ClientID != client.ClientID {
		return nil, nil
	}
	loaded := &RefreshToken{Token: token, ClientID: metadata.ClientID, Scopes: metadata.Scopes}
	if metadata.ExpiresAt != nil {
		loaded.ExpiresAt = time.Unix(*metadata.ExpiresAt, 0)
	}
	return loaded, nil
}

// endGrantOnReuse ends the grant of a rotated refresh token presented
// again by the client it was issued to, more than refreshReuseGrace
// after it was rotated: the newer tokens may be in someone else's hands
// (OAuth 2.1 section 4.3.1). Within the grace period the presentation is
// taken as a duplicate, such as two concurrent refreshes, and only
// refused.
//
// Once the grant has ended, the record of the rotation is deleted, so
// presenting the same token again costs one lookup.
func (p *Proxy) endGrantOnReuse(ctx context.Context, client *Client, key string) error {
	rotated, ok, err := p.rotated.Get(ctx, key)
	if err != nil || !ok || rotated.ClientID != client.ClientID {
		return err
	}
	if pyTime(p.opts.Now())-rotated.RotatedAt <= refreshReuseGrace.Seconds() {
		return nil
	}
	set, ok, err := p.upstreamTokens.Get(ctx, rotated.UpstreamTokenID)
	if err != nil {
		return err
	}
	if ok && set.RefreshToken != nil {
		p.revokeUpstream(ctx, *set.RefreshToken)
	}
	if err = p.endGrant(ctx, rotated.UpstreamTokenID); err != nil {
		return err
	}
	p.logger.Warn("Rotated refresh token reused; ended its grant", "client_id", client.ClientID)
	_, err = p.rotated.Delete(ctx, key)
	return err
}

// endGrant ends a grant, so every token of the proxy's that names it
// stops working. The marker is written before the upstream tokens are
// deleted, and a refresh checks it after it writes them, so a refresh
// that races this cannot bring the grant back.
func (p *Proxy) endGrant(ctx context.Context, grantID string) error {
	if err := p.ended.Put(ctx, grantID, endedGrant{EndedAt: pyTime(p.opts.Now())}, p.opts.FallbackRefreshTokenExpiry); err != nil {
		return err
	}
	_, err := p.upstreamTokens.Delete(ctx, grantID)
	return err
}

// storeRefreshed stores a grant's refreshed upstream tokens unless the
// grant has ended, and reports whether it is still alive. When the grant
// ended while the refresh was in flight, the tokens are deleted again.
func (p *Proxy) storeRefreshed(ctx context.Context, set UpstreamTokenSet, ttl time.Duration) (bool, error) {
	if err := p.upstreamTokens.Put(ctx, set.UpstreamTokenID, set, ttl); err != nil {
		return false, err
	}
	_, ended, err := p.ended.Get(ctx, set.UpstreamTokenID)
	if err != nil || !ended {
		return !ended, err
	}
	_, err = p.upstreamTokens.Delete(ctx, set.UpstreamTokenID)
	return false, err
}

// ExchangeRefreshToken refreshes the grant's upstream tokens and rotates
// the client's: it issues a new access token and refresh token, and the
// one presented stops working. The refresh token is used up only once the
// upstream refresh has succeeded, so a failure leaves it for a retry; of
// several requests that present it, only one rotates it.
func (b *proxyBackend) ExchangeRefreshToken(ctx context.Context, client *Client, token *RefreshToken, scopes []string) (*Token, error) {
	p := b.p
	issuer := p.jwt()
	if issuer == nil {
		return nil, errNoRoutes
	}
	claims, err := issuer.verify(token.Token, tokenUseRefresh)
	if err != nil {
		return nil, &TokenError{Code: "invalid_grant", Description: "Invalid refresh token"}
	}
	refreshJTI, _ := claims["jti"].(string)
	mapping, ok, err := p.jtis.Get(ctx, refreshJTI)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &TokenError{Code: "invalid_grant", Description: "Refresh token mapping not found"}
	}
	// The grant's lock keeps this process's refreshes of a grant, the
	// client's and the transparent ones, from presenting one upstream
	// refresh token twice: a provider that rotates refresh tokens refuses
	// the second, and one with reuse detection ends the grant. Python
	// locks only the transparent refresh.
	unlock, err := p.locks.lock(ctx, mapping.UpstreamTokenID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Another request may have rotated this refresh token while this one
	// waited.
	_, live, err := p.refreshTokens.Get(ctx, hashed(token.Token))
	if err != nil {
		return nil, err
	}
	if !live {
		return nil, &TokenError{Code: "invalid_grant", Description: "Refresh token already used"}
	}
	set, ok, err := p.upstreamTokens.Get(ctx, mapping.UpstreamTokenID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &TokenError{Code: "invalid_grant", Description: "Upstream token not found"}
	}
	if set.RefreshToken == nil || *set.RefreshToken == "" {
		return nil, &TokenError{Code: "invalid_grant", Description: "Refresh not supported for this token"}
	}
	response, err := p.refreshUpstream(ctx, *set.RefreshToken, scopes)
	if err != nil {
		if upstreamErrorCode(err) == "invalid_grant" {
			return nil, &TokenError{Code: "invalid_grant", Description: "Upstream refresh token was rejected"}
		}
		return nil, err
	}
	if n, ok := intField(response, "expires_in"); ok && n <= 0 {
		return nil, &TokenError{Code: "invalid_grant", Description: "Upstream access token has a non-positive expires_in"}
	}
	refreshed, l, hookErr := p.applyRefresh(&set, response, scopes)
	extracted, claimsErr := p.extractClaims(ctx, set.RawTokenData)
	if claimsErr == nil {
		set.UpstreamClaims = nonNilClaims(extracted)
	}
	// The refreshed upstream tokens are kept even when a hook failed,
	// since the provider may have rotated its refresh token.
	alive, err := p.storeRefreshed(ctx, set, l.storeTTL())
	switch {
	case hookErr != nil:
		return nil, hookErr
	case claimsErr != nil:
		return nil, claimsErr
	case err != nil:
		return nil, err
	case !alive:
		return nil, &TokenError{Code: "invalid_grant", Description: "Grant was revoked"}
	}
	consumed, err := p.refreshTokens.Delete(ctx, hashed(token.Token))
	if err != nil {
		return nil, err
	}
	if !consumed {
		return nil, &TokenError{Code: "invalid_grant", Description: "Refresh token already used"}
	}
	tokens, err := p.issueTokens(ctx, issuer, client.ClientID, refreshed, set.UpstreamTokenID, l, extracted, true)
	if err != nil {
		return nil, err
	}
	if _, err := p.jtis.Delete(ctx, refreshJTI); err != nil {
		return nil, err
	}
	rotated := rotatedRefreshToken{ClientID: client.ClientID, UpstreamTokenID: set.UpstreamTokenID, RotatedAt: pyTime(p.opts.Now())}
	if err := p.rotated.Put(ctx, hashed(token.Token), rotated, secs(l.refresh)); err != nil {
		return nil, err
	}
	return tokens, p.renewRegistration(ctx, client.ClientID)
}

// refreshUpstream refreshes at the upstream token endpoint, sending the
// scopes the hook prepares, or scopes.
func (p *Proxy) refreshUpstream(ctx context.Context, refreshToken string, scopes []string) (map[string]any, error) {
	if hook := p.opts.Hooks.PrepareScopesForUpstreamRefresh; hook != nil {
		scopes = hook(scopes)
	}
	params := url.Values{}
	if len(scopes) > 0 {
		params.Set("scope", scopeString(scopes))
	}
	for name, value := range p.opts.ExtraTokenParams {
		params.Set(name, value)
	}
	return p.upstream.refreshToken(ctx, p.opts.UpstreamTokenEndpoint, refreshToken, params)
}

// applyRefresh puts an upstream refresh response into set, as Python
// FastMCP does, and returns the scopes granted and the grant's new
// lifetimes. A rotated upstream refresh token replaces the old one; its
// lifetime is refresh_expires_in, or the one it had, or the fallback.
// When TranslateScopesFromIDP panics, set is still complete, with the
// untranslated scopes, so the caller can keep a rotated refresh token,
// and the panic is returned as an error.
func (p *Proxy) applyRefresh(set *UpstreamTokenSet, response map[string]any, scopes []string) ([]string, grantLifetimes, error) {
	now := p.opts.Now()
	l := grantLifetimes{upstreamAccess: int64(defaultAccessTokenExpiry / time.Second)}
	if n, ok := lifetimeField(response, "expires_in"); ok {
		l.upstreamAccess = n
	} else if p.opts.FallbackAccessTokenExpiry > 0 {
		l.upstreamAccess = int64(p.opts.FallbackAccessTokenExpiry / time.Second)
	}
	l.access = l.upstreamAccess
	if p.opts.AccessTokenExpiry > 0 {
		l.access = int64(p.opts.AccessTokenExpiry / time.Second)
	}
	set.AccessToken, _ = response["access_token"].(string)
	set.ExpiresAt = pyTime(now.Add(secs(l.upstreamAccess)))
	refreshed := scopes
	if scope, ok := response["scope"]; ok {
		refreshed = parseScopes(scope)
	}
	refreshed, hookErr := p.translateScopes(refreshed)
	set.Scope = scopeString(refreshed)
	if rotated, _ := response["refresh_token"].(string); rotated != "" {
		set.RefreshToken = &rotated
		switch n, ok := lifetimeField(response, "refresh_expires_in"); {
		case ok && n != 0:
			l.refresh = n
			expiresAt := pyTime(now.Add(secs(n)))
			set.RefreshTokenExpiresAt = &expiresAt
		case set.RefreshTokenExpiresAt != nil:
			l.refresh = secondsUntil(*set.RefreshTokenExpiresAt, now)
		default:
			l.refresh = int64(p.opts.FallbackRefreshTokenExpiry / time.Second)
			expiresAt := pyTime(now.Add(p.opts.FallbackRefreshTokenExpiry))
			set.RefreshTokenExpiresAt = &expiresAt
		}
	}
	merged := map[string]any{}
	for k, v := range set.RawTokenData {
		merged[k] = v
	}
	for k, v := range response {
		merged[k] = v
	}
	set.RawTokenData = merged
	if l.refresh == 0 {
		l.refresh = int64(p.opts.FallbackRefreshTokenExpiry / time.Second)
		if set.RefreshTokenExpiresAt != nil {
			l.refresh = secondsUntil(*set.RefreshTokenExpiresAt, now)
		}
	}
	l.refresh = max(l.refresh, 1)
	return refreshed, l, hookErr
}

// translateScopes applies [ProxyHooks.TranslateScopesFromIDP], and
// returns a list that is never nil, so a token response always says
// which scopes it grants. A hook that panics returns the scopes as they
// were, with the panic as an error, since the hook runs after an upstream
// refresh that may have rotated the refresh token, which must still be
// stored.
func (p *Proxy) translateScopes(scopes []string) (translated []string, err error) {
	translated = scopes
	if hook := p.opts.Hooks.TranslateScopesFromIDP; hook != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("oauth: translating upstream scopes: panic: %v", r)
				}
			}()
			translated = hook(scopes)
		}()
		if err != nil {
			translated = scopes
		}
	}
	if translated == nil {
		translated = []string{}
	}
	return translated, err
}

// extractClaims applies [ProxyHooks.ExtractUpstreamClaims]. A hook that
// panics fails like one that returns an error: a refresh calls it after
// the upstream provider may have rotated its refresh token, and the
// rotated token must still be stored.
func (p *Proxy) extractClaims(ctx context.Context, tokens map[string]any) (claims map[string]any, err error) {
	hook := p.opts.Hooks.ExtractUpstreamClaims
	if hook == nil {
		return nil, nil
	}
	defer func() {
		if r := recover(); r != nil {
			claims, err = nil, fmt.Errorf("oauth: extracting upstream claims: panic: %v", r)
		}
	}()
	if claims, err = hook(ctx, tokens); err != nil {
		return nil, fmt.Errorf("oauth: extracting upstream claims: %w", err)
	}
	return claims, nil
}

// nonNilClaims returns claims, or an empty map for none, which a token
// set records as "the latest refresh found no claims".
func nonNilClaims(claims map[string]any) map[string]any {
	if claims == nil {
		return map[string]any{}
	}
	return claims
}

// parseScopes reads a scope member of a token response as Python
// FastMCP's parse_scopes does: a list, a JSON array in a string, or
// scopes separated by spaces or commas.
func parseScopes(value any) []string {
	var items []any
	switch v := value.(type) {
	case []any:
		items = v
	case string:
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, "[") && json.Unmarshal([]byte(v), &items) == nil {
			break
		}
		return strings.Fields(strings.ReplaceAll(v, ",", " "))
	default:
		return nil
	}
	scopes := []string{}
	for _, item := range items {
		if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes
}
