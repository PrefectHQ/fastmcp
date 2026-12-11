package oauth

import (
	"container/list"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// loadAccessToken swaps a token the proxy issued for its grant's upstream
// access token and verifies that, Python FastMCP's load_access_token. It
// returns nil for a token that is not valid, and an error when it cannot
// tell, such as when the store or the verifier fails.
//
// An upstream access token that has expired, or will within
// TokenExpiryThreshold, is refreshed first, under a lock per grant so
// that concurrent requests in this process refresh it once. A refresh
// that fails because another replica rotated the upstream refresh token
// first reads the grant again.
func (p *Proxy) loadAccessToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	issuer := p.jwt()
	if issuer == nil {
		return nil, nil
	}
	claims, err := issuer.verify(token, tokenUseAccess)
	if err != nil {
		return nil, nil //nolint:nilerr // A token that does not verify is not valid, which is not a failure.
	}
	if claims["fastmcp_grant"] == idJAGGrant {
		return p.identityToken(ctx, token, claims)
	}
	jti, _ := claims["jti"].(string)
	upstreamClaims, _ := claims["upstream_claims"].(map[string]any)
	set, ok, err := p.grantOf(ctx, jti)
	if err != nil || !ok {
		return nil, err
	}
	validated, err := p.verifyUpstream(ctx, &set)
	if err != nil {
		return nil, err
	}
	if p.needsRefresh(&set) && (validated == nil || p.opts.TokenExpiryThreshold > 0) {
		if set, validated, err = p.refreshForRequest(ctx, set, validated); err != nil {
			return nil, err
		}
	}
	if validated == nil {
		return nil, nil
	}
	if p.opts.Hooks.AlternateVerification {
		if validated = p.withUpstreamAccessToken(validated, &set); validated == nil {
			return nil, nil
		}
	}
	// Claims from the latest refresh are newer than the ones the token
	// carries from when it was issued.
	if set.UpstreamClaims != nil {
		upstreamClaims = set.UpstreamClaims
	}
	if len(upstreamClaims) > 0 {
		copied := *validated
		copied.Claims = maps.Clone(validated.Claims)
		if copied.Claims == nil {
			copied.Claims = map[string]any{}
		}
		copied.Claims["upstream_claims"] = upstreamClaims
		validated = &copied
	}
	return validated, nil
}

// grantOf returns the live grant a jti names.
func (p *Proxy) grantOf(ctx context.Context, jti string) (UpstreamTokenSet, bool, error) {
	mapping, ok, err := p.jtis.Get(ctx, jti)
	if err != nil || !ok {
		return UpstreamTokenSet{}, false, err
	}
	set, ok, err := p.upstreamTokens.Get(ctx, mapping.UpstreamTokenID)
	if err != nil || !ok {
		return UpstreamTokenSet{}, false, err
	}
	// A refresh that raced the grant's end can leave its tokens behind,
	// so the marker decides.
	_, ended, err := p.ended.Get(ctx, mapping.UpstreamTokenID)
	if err != nil || ended {
		return UpstreamTokenSet{}, false, err
	}
	return set, true, nil
}

// verificationToken is the upstream token the TokenVerifier checks.
func (p *Proxy) verificationToken(set *UpstreamTokenSet) string {
	if hook := p.opts.Hooks.VerificationToken; hook != nil {
		return hook(set)
	}
	return set.AccessToken
}

// verifyUpstream verifies the grant's upstream token, and returns nil
// when it is not valid or there is none to verify.
func (p *Proxy) verifyUpstream(ctx context.Context, set *UpstreamTokenSet) (*fastmcp.VerifiedToken, error) {
	token := p.verificationToken(set)
	if token == "" {
		return nil, nil
	}
	verified, err := p.verifier.VerifyToken(ctx, token)
	if errors.Is(err, fastmcp.ErrInvalidToken) {
		return nil, nil
	}
	return verified, err
}

// needsRefresh reports whether the grant can refresh and its upstream
// access token expires within TokenExpiryThreshold.
func (p *Proxy) needsRefresh(set *UpstreamTokenSet) bool {
	return set.RefreshToken != nil && *set.RefreshToken != "" && p.expiresSoon(set)
}

func (p *Proxy) expiresSoon(set *UpstreamTokenSet) bool {
	return set.ExpiresAt <= pyTime(p.opts.Now().Add(p.opts.TokenExpiryThreshold))
}

// refreshForRequest refreshes the grant's upstream tokens for a request,
// under the grant's lock, unless another request did while this one
// waited, and verifies the result. When the refresh fails it reads the
// grant again, since another replica may have refreshed it, and the
// grant as read then decides.
func (p *Proxy) refreshForRequest(ctx context.Context, set UpstreamTokenSet, validated *fastmcp.VerifiedToken) (UpstreamTokenSet, *fastmcp.VerifiedToken, error) {
	unlock, err := p.locks.lock(ctx, set.UpstreamTokenID)
	if err != nil {
		return set, nil, err
	}
	defer unlock()
	current, verified, err := p.refreshLocked(ctx, set, validated)
	var verifyErr *upstreamVerifyError
	switch {
	case err == nil:
		return current, verified, nil
	case errors.As(err, &verifyErr):
		return set, nil, verifyErr.err
	}
	p.logger.Debug("Transparent upstream refresh failed", "error", err)
	// A grant that is gone was revoked or ended, even if its old token
	// still verifies, and one that cannot be read is refused too: the
	// token fails closed, with 401, rather than 500.
	reloaded, ok, err := p.upstreamTokens.Get(ctx, set.UpstreamTokenID)
	if err != nil || !ok {
		return current, nil, nil
	}
	reverified, err := p.verifyUpstream(ctx, &reloaded)
	if err != nil {
		return set, nil, err
	}
	if reverified != nil {
		current = reloaded
	}
	return current, reverified, nil
}

// upstreamVerifyError is a verifier's failure to tell whether a token is
// valid, which ends a request rather than counting as a failed refresh.
type upstreamVerifyError struct{ err error }

func (e *upstreamVerifyError) Error() string { return e.err.Error() }

// refreshLocked reads the grant again, since another request may have
// refreshed it while this one waited for the lock, and refreshes it when
// it still expires soon. On a failed refresh it returns the grant as it
// read it, and what the verifier said about that.
func (p *Proxy) refreshLocked(ctx context.Context, set UpstreamTokenSet, validated *fastmcp.VerifiedToken) (UpstreamTokenSet, *fastmcp.VerifiedToken, error) {
	current, ok, err := p.upstreamTokens.Get(ctx, set.UpstreamTokenID)
	if err != nil {
		return set, validated, err
	}
	if ok {
		set = current
	}
	verified, err := p.verifyUpstream(ctx, &set)
	if err != nil {
		return set, nil, &upstreamVerifyError{err}
	}
	if !p.expiresSoon(&set) {
		return set, verified, nil
	}
	refreshed, err := p.transparentRefresh(ctx, set)
	if err != nil {
		return set, verified, err
	}
	if verified, err = p.verifyUpstream(ctx, &refreshed); err != nil {
		return set, nil, &upstreamVerifyError{err}
	}
	return refreshed, verified, nil
}

// transparentRefresh refreshes the grant's upstream tokens and stores
// them, without rotating the client's tokens, Python FastMCP's
// _try_transparent_refresh. Claims that cannot be extracted are dropped,
// so the refreshed tokens are still kept.
func (p *Proxy) transparentRefresh(ctx context.Context, set UpstreamTokenSet) (UpstreamTokenSet, error) {
	scopes := strings.Fields(set.Scope)
	response, err := p.refreshUpstream(ctx, *set.RefreshToken, scopes)
	if err != nil {
		return set, err
	}
	_, l, hookErr := p.applyRefresh(&set, response, scopes)
	claims, err := p.extractClaims(ctx, set.RawTokenData)
	if err != nil {
		p.logger.Debug("Upstream claim extraction failed after refresh", "error", err)
		claims = nil
	}
	set.UpstreamClaims = nonNilClaims(claims)
	// The refreshed tokens are stored before a hook's failure is
	// reported, since the provider may have rotated its refresh token.
	alive, err := p.storeRefreshed(ctx, set, l.storeTTL())
	switch {
	case err != nil:
	case hookErr != nil:
		err = hookErr
	case !alive:
		err = &TokenError{Code: "invalid_grant", Description: "Grant was revoked"}
	}
	return set, err
}

// withUpstreamAccessToken returns the verified token with the upstream
// access token's value, scopes, and expiry, for a verifier that checked
// another token, such as the ID token. It returns nil when the upstream
// scopes lack one of the proxy's required scopes and the verifier, which
// has no required scopes of its own, could not check them.
func (p *Proxy) withUpstreamAccessToken(validated *fastmcp.VerifiedToken, set *UpstreamTokenSet) *fastmcp.VerifiedToken {
	copied := *validated
	copied.Token = set.AccessToken
	if scopes := strings.Fields(set.Scope); len(scopes) > 0 {
		copied.Scopes = scopes
	}
	copied.ExpiresAt = time.Unix(int64(set.ExpiresAt), 0)
	if len(p.verifier.RequiredScopes()) == 0 {
		for _, s := range p.RequiredScopes() {
			if !slices.Contains(copied.Scopes, s) {
				return nil
			}
		}
	}
	return &copied
}

// maxRefreshLocks is how many grants' locks a process keeps; past it,
// the least recently used is dropped. Python FastMCP keeps the same
// number.
const maxRefreshLocks = 10_000

// refreshLocks are a lock per grant, so that the requests one process
// serves refresh a grant's upstream tokens once at a time. They do not
// coordinate replicas; a replica whose refresh fails because another
// rotated the upstream refresh token reads the grant again.
type refreshLocks struct {
	mu    sync.Mutex
	locks map[string]*list.Element
	// order holds the grant IDs, most recently used first.
	order list.List
}

// refreshLock is one grant's lock: a channel with room for one holder,
// so a waiter can give up when its request ends.
type refreshLock struct {
	grantID string
	ch      chan struct{}
}

// lock waits for the grant's lock, or for ctx to end, and returns the
// function that releases it.
func (l *refreshLocks) lock(ctx context.Context, grantID string) (func(), error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*list.Element{}
	}
	elem, ok := l.locks[grantID]
	if ok {
		l.order.MoveToFront(elem)
	} else {
		elem = l.order.PushFront(&refreshLock{grantID: grantID, ch: make(chan struct{}, 1)})
		l.locks[grantID] = elem
		if l.order.Len() > maxRefreshLocks {
			oldest, _ := l.order.Remove(l.order.Back()).(*refreshLock)
			delete(l.locks, oldest.grantID)
		}
	}
	lock, _ := elem.Value.(*refreshLock)
	l.mu.Unlock()
	select {
	case lock.ch <- struct{}{}:
		return func() { <-lock.ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
