package oauth

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// rotatingUpstream answers a refresh with a rotated refresh token, which
// spends the old one.
var rotatingUpstream = answer(http.StatusOK, `{"access_token": "fresh", "expires_in": 3600, "refresh_token": "rotated-upstream"}`)

// panickingScopes is a TranslateScopesFromIDP hook that panics.
func panickingScopes(o *ProxyOptions) {
	o.Hooks.TranslateScopesFromIDP = func([]string) []string { panic("hook") }
}

// storedUpstreamRefresh is the grant's stored upstream refresh token.
func (p *internalProxy) storedUpstreamRefresh(t *testing.T) string {
	t.Helper()
	set, _, err := p.upstreamTokens.Get(context.Background(), "grant")
	if err != nil || set.RefreshToken == nil {
		t.Fatalf("upstream tokens = %+v, %v", set, err)
	}
	return *set.RefreshToken
}

// A panic in a hook after the upstream rotated its refresh token fails
// the request, and the rotated token is kept, since the old one is spent.
func TestHookPanicAfterARefreshKeepsTheRotatedToken(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, rotatingUpstream, panickingScopes)
	tokens := p.seed(t, time.Hour)
	b := &proxyBackend{p: p.Proxy}
	client := &Client{ClientID: "client"}
	refresh, err := b.LoadRefreshToken(context.Background(), client, tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ExchangeRefreshToken(context.Background(), client, refresh, []string{"read"}); err == nil {
		t.Error("ExchangeRefreshToken succeeded, want the hook's panic as an error")
	}
	if got := p.storedUpstreamRefresh(t); got != "rotated-upstream" {
		t.Errorf("stored upstream refresh token = %q, want the rotated one", got)
	}
}

func TestHookPanicAfterATransparentRefreshKeepsTheRotatedToken(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, rotatingUpstream, panickingScopes)
	tokens := p.seed(t, -time.Minute)
	if got := p.subject(context.Background(), tokens.AccessToken); got != "refused" {
		t.Errorf("loadAccessToken = %q, want refused", got)
	}
	if got := p.storedUpstreamRefresh(t); got != "rotated-upstream" {
		t.Errorf("stored upstream refresh token = %q, want the rotated one", got)
	}
}
