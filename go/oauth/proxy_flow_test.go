package oauth_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

func TestProxyFlowIssuesTokensThatVerify(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	if got := f.verify(tokens.AccessToken); got != "alice" {
		t.Errorf("verify = %q, want alice", got)
	}
	if tokens.RefreshToken == "" || tokens.ExpiresIn != 3600 {
		t.Errorf("tokens = %+v, want a refresh token and an hour", tokens)
	}
}

func TestProxyTokensNameTheIssuerAndResource(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	claims := claimsOf(t, tokens.AccessToken)
	if claims["iss"] != "http://localhost:8000/" || claims["aud"] != "http://localhost:8000/mcp" {
		t.Errorf("claims = %v, want the issuer and the MCP endpoint's URL", claims)
	}
	refresh := claimsOf(t, tokens.RefreshToken)
	if refresh["token_use"] != "refresh" || refresh["grant"] == nil {
		t.Errorf("refresh claims = %v, want token_use refresh and a grant", refresh)
	}
}

func TestProxyNeverGivesTheClientUpstreamTokens(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID := f.registerClient()
	redirect := f.authorize(clientID)
	tokens := f.exchange(clientID, redirect.Query().Get("code"))
	refreshed := f.refresh(clientID, tokens.RefreshToken)
	verified, err := f.proxy.VerifyToken(context.Background(), refreshed.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range []string{redirect.String(), tokens.raw, refreshed.raw} {
		if strings.Contains(response, verified.Token) || strings.Contains(response, "id_token") {
			t.Errorf("a client response carries an upstream token: %s", response)
		}
	}
	if strings.Count(tokens.raw+refreshed.raw, ".") != 8 {
		t.Errorf("responses = %s %s, want four JWTs of the proxy's", tokens.raw, refreshed.raw)
	}
}

func TestProxyRefusesTokensItDidNotIssueForThisResource(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	issued := claimsOf(t, tokens.AccessToken)
	with := func(changes jwt.MapClaims) string {
		claims := jwt.MapClaims{}
		for k, v := range issued {
			claims[k] = v
		}
		for k, v := range changes {
			claims[k] = v
		}
		return forge(t, claims)
	}
	cases := []struct {
		name  string
		token string
	}{
		{"garbage", "not-a-jwt"},
		{"refresh token as access token", tokens.RefreshToken},
		{"unknown jti", with(jwt.MapClaims{"jti": "unknown"})},
		{"wrong aud", with(jwt.MapClaims{"aud": "http://localhost:8000/other"})},
		{"wrong issuer", with(jwt.MapClaims{"iss": "https://evil.example/"})},
		{"expired", with(jwt.MapClaims{"exp": time.Now().Add(-time.Hour).Unix()})},
		{"no exp", with(jwt.MapClaims{"exp": nil})},
		{"no jti", with(jwt.MapClaims{"jti": ""})},
		{"other signing key", func() string {
			token, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, issued).SignedString([]byte("other"))
			return token
		}()},
		{"upstream token itself", f.idp.Token(jwt.MapClaims{"iss": f.idp.URL, "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := f.verify(c.token); got != "refused" {
				t.Errorf("verify = %q, want refused", got)
			}
		})
	}
}

func TestProxyRefusesTokensBeforeRoutes(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	opts := proxyOptions(f)
	unbound, err := oauth.NewProxy(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unbound.VerifyToken(context.Background(), tokens.AccessToken); err == nil {
		t.Error("a proxy without routes verified a token")
	}
}

func TestProxyRotatesRefreshTokens(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID, tokens := f.login()
	refreshed := f.refresh(clientID, tokens.RefreshToken)
	if refreshed.AccessToken == "" || refreshed.RefreshToken == tokens.RefreshToken {
		t.Fatalf("refresh = %s, want new tokens", refreshed.raw)
	}
	if got := f.verify(refreshed.AccessToken); got != "alice" {
		t.Errorf("verify(new) = %q, want alice", got)
	}
	if again := f.refresh(clientID, tokens.RefreshToken); again.Error != "invalid_grant" {
		t.Errorf("reusing the old refresh token = %s, want invalid_grant", again.raw)
	}
	if got := f.verify(refreshed.AccessToken); got != "alice" {
		t.Errorf("after a reuse within the grace period, verify = %q, want alice", got)
	}
}

func TestProxyEndsTheGrantWhenARotatedTokenIsReusedLate(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID, tokens := f.login()
	refreshed := f.refresh(clientID, tokens.RefreshToken)
	f.clock.advance(61 * time.Second)
	if again := f.refresh(clientID, tokens.RefreshToken); again.Error != "invalid_grant" {
		t.Fatalf("reuse = %s, want invalid_grant", again.raw)
	}
	if got := f.verify(refreshed.AccessToken); got != "refused" {
		t.Errorf("verify(new access token) = %q, want refused", got)
	}
	if again := f.refresh(clientID, refreshed.RefreshToken); again.Error != "invalid_grant" {
		t.Errorf("refresh with the newest token = %s, want invalid_grant", again.raw)
	}
	if len(f.idp.Revoked()) != 1 {
		t.Errorf("upstream revocations = %v, want the upstream refresh token", f.idp.Revoked())
	}
	if _, found, _ := f.store.Get(context.Background(), "mcp-rotated-refresh-tokens", hashOf(tokens.RefreshToken)); found {
		t.Error("the rotation record outlived the grant it ended")
	}
}

func TestProxyRefusesAnotherClientsRefreshToken(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	other := f.registerClient()
	if got := f.refresh(other, tokens.RefreshToken); got.Error != "invalid_grant" {
		t.Errorf("refresh as another client = %s, want invalid_grant", got.raw)
	}
}

func TestProxyRefreshesAnExpiredUpstreamTokenOnRequest(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.AccessTokenExpiry = 24 * time.Hour })
	_, tokens := f.login()
	f.clock.advance(2 * time.Hour)
	// The provider's clock is the real one, so its next token says when
	// it expires by the test's.
	f.idp.SetTokenOptions(authtest.TokenOptions{Claims: map[string]any{"exp": f.clock.Now().Add(time.Hour).Unix()}})
	if got := f.verify(tokens.AccessToken); got != "alice" {
		t.Errorf("verify after the upstream token expired = %q, want alice", got)
	}
	if got := f.idp.Requests(f.idp.TokenURL()); got != 2 {
		t.Errorf("token requests = %d, want the code exchange and one refresh", got)
	}
	if got := f.verify(tokens.AccessToken); got != "alice" || f.idp.Requests(f.idp.TokenURL()) != 2 {
		t.Errorf("verify again = %q, want alice without another refresh", got)
	}
}

func TestProxyRefusesItsTokenOnceItExpires(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	f.clock.advance(2 * time.Hour)
	if got := f.verify(tokens.AccessToken); got != "refused" {
		t.Errorf("verify = %q, want refused", got)
	}
}

func TestProxyRedeemsACodeOnce(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID := f.registerClient()
	code := f.code(clientID)
	if first := f.exchange(clientID, code); first.AccessToken == "" {
		t.Fatalf("first exchange = %s", first.raw)
	}
	if second := f.exchange(clientID, code); second.Error != "invalid_grant" {
		t.Errorf("second exchange = %s, want invalid_grant", second.raw)
	}
}

func TestProxyRefusesCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(f *proxyFixture, clientID string, form url.Values)
	}{
		{"expired", func(f *proxyFixture, _ string, _ url.Values) { f.clock.advance(6 * time.Minute) }},
		{"another client's", func(f *proxyFixture, _ string, form url.Values) { form.Set("client_id", f.registerClient()) }},
		{"wrong verifier", func(_ *proxyFixture, _ string, form url.Values) { form.Set("code_verifier", strings.Repeat("b", 43)) }},
		{"unknown", func(_ *proxyFixture, _ string, form url.Values) { form.Set("code", "unknown") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t)
			clientID := f.registerClient()
			form := codeExchange(f.code(clientID))
			form.Set("client_id", clientID)
			c.mutate(f, clientID, form)
			if got := f.token(form); got.Error != "invalid_grant" {
				t.Errorf("exchange = %s, want invalid_grant", got.raw)
			}
		})
	}
}

func TestProxyRefusesAnUpstreamTokenThatHasExpired(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	f.idp.SetTokenOptions(authtest.TokenOptions{ExpiresIn: -1})
	clientID := f.registerClient()
	code := f.code(clientID)
	if got := f.exchange(clientID, code); got.Error != "invalid_grant" {
		t.Fatalf("exchange = %s, want invalid_grant", got.raw)
	}
	// The code is not used up, since the refusal comes first.
	if _, found, _ := f.store.Get(context.Background(), "mcp-authorization-codes", code); !found {
		t.Error("the refused exchange used up the code")
	}
}

func TestProxyRevokesAccessTokens(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID, tokens := f.login()
	rec := f.do(http.MethodPost, "/revoke", url.Values{"client_id": {clientID}, "token": {tokens.AccessToken}})
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body.String())
	}
	if got := f.verify(tokens.AccessToken); got != "refused" {
		t.Errorf("verify(revoked) = %q, want refused", got)
	}
	if len(f.idp.Revoked()) != 1 {
		t.Errorf("upstream revocations = %v, want the upstream access token", f.idp.Revoked())
	}
	if refreshed := f.refresh(clientID, tokens.RefreshToken); refreshed.AccessToken == "" {
		t.Errorf("refresh after revoking the access token = %s, want new tokens", refreshed.raw)
	}
}

func TestProxyRevokingARefreshTokenEndsTheGrant(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID, tokens := f.login()
	rec := f.do(http.MethodPost, "/revoke", url.Values{"client_id": {clientID}, "token": {tokens.RefreshToken}})
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body.String())
	}
	if got := f.verify(tokens.AccessToken); got != "refused" {
		t.Errorf("verify(access token of the revoked grant) = %q, want refused", got)
	}
	if got := f.refresh(clientID, tokens.RefreshToken); got.Error != "invalid_grant" {
		t.Errorf("refresh = %s, want invalid_grant", got.raw)
	}
}

func TestProxyIgnoresRevocationOfAnotherClientsToken(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	other := f.registerClient()
	for _, token := range []string{tokens.AccessToken, tokens.RefreshToken} {
		f.do(http.MethodPost, "/revoke", url.Values{"client_id": {other}, "token": {token}})
	}
	if got := f.verify(tokens.AccessToken); got != "alice" {
		t.Errorf("verify = %q, want alice", got)
	}
	if len(f.idp.Revoked()) != 0 {
		t.Errorf("upstream revocations = %v, want none", f.idp.Revoked())
	}
}
