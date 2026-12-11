package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/store"
)

var errVerifier = errors.New("verifier unavailable")

// scriptVerifier answers each upstream token as its map says: a subject,
// or "error" for a failure to tell. Any other token is invalid.
type scriptVerifier struct {
	mu      sync.Mutex
	answers map[string]string
	claims  map[string]any
}

func (v *scriptVerifier) set(token, answer string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.answers[token] = answer
}

func (v *scriptVerifier) VerifyToken(_ context.Context, token string) (*fastmcp.VerifiedToken, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch answer := v.answers[token]; answer {
	case "":
		return nil, fastmcp.ErrInvalidToken
	case "error":
		return nil, errVerifier
	default:
		return &fastmcp.VerifiedToken{Token: token, Subject: answer, Claims: v.claims}, nil
	}
}

func (v *scriptVerifier) RequiredScopes() []string { return nil }

// internalProxy is a proxy over a memory store whose upstream token
// endpoint is handler, or nothing when handler is nil, with routes for
// /mcp.
type internalProxy struct {
	*Proxy
	verifier *scriptVerifier
	store    *store.Memory
}

func newInternalProxy(t *testing.T, handler http.HandlerFunc, mutate ...func(*ProxyOptions)) *internalProxy {
	t.Helper()
	endpoint := "http://127.0.0.1:0/token"
	if handler != nil {
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		endpoint = srv.URL
	}
	v := &scriptVerifier{answers: map[string]string{}}
	s := store.NewMemory()
	opts := ProxyOptions{
		UpstreamAuthorizationEndpoint:     "https://idp.example/authorize",
		UpstreamTokenEndpoint:             endpoint,
		UpstreamClientID:                  "upstream-client",
		UpstreamClientSecret:              "secret",
		TokenVerifier:                     v,
		BaseURL:                           "http://localhost:8000",
		Store:                             s,
		Consent:                           ConsentDisabled,
		InsecureAllowAnyClientRedirectURI: true,
		Logger:                            slog.New(slog.DiscardHandler),
	}
	for _, m := range mutate {
		m(&opts)
	}
	p, err := NewProxy(opts)
	if err != nil {
		t.Fatal(err)
	}
	p.Routes("/mcp")
	return &internalProxy{Proxy: p, verifier: v, store: s}
}

// answer is a token endpoint that answers every request with status and
// body.
func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// seed stores a grant whose upstream access token is "upstream-access",
// valid for expiresIn, with an upstream refresh token, and returns the
// proxy's tokens for it.
func (p *internalProxy) seed(t *testing.T, expiresIn time.Duration) *Token {
	t.Helper()
	refresh := "upstream-refresh"
	set := UpstreamTokenSet{
		UpstreamTokenID: "grant",
		AccessToken:     "upstream-access",
		RefreshToken:    &refresh,
		ExpiresAt:       pyTime(time.Now().Add(expiresIn)),
		Scope:           "read",
		ClientID:        "client",
		RawTokenData:    map[string]any{},
	}
	ctx := context.Background()
	if err := p.upstreamTokens.Put(ctx, "grant", set, time.Hour); err != nil {
		t.Fatal(err)
	}
	tokens, err := p.issueTokens(ctx, p.jwt(), "client", []string{"read"}, "grant", grantLifetimes{access: 3600, refresh: 3600}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

// subject is what loadAccessToken makes of token: the subject, "refused",
// or the error.
func (p *internalProxy) subject(ctx context.Context, token string) string {
	verified, err := p.loadAccessToken(ctx, token)
	switch {
	case err != nil:
		return err.Error()
	case verified == nil:
		return "refused"
	}
	return verified.Subject
}

func TestCodeLifetimes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		idp           map[string]any
		expiresIn     int64
		hasExpiresIn  bool
		hasRefresh    bool
		fallback, own time.Duration
		want          grantLifetimes
	}{
		{"expires_in", map[string]any{}, 60, true, true, 0, 0, grantLifetimes{60, 60, 31536000}},
		{"fallback", map[string]any{}, 0, false, true, time.Minute, 0, grantLifetimes{60, 60, 31536000}},
		{"refresh without expires_in", map[string]any{}, 0, false, true, 0, 0, grantLifetimes{3600, 3600, 31536000}},
		{"no refresh, no expires_in", map[string]any{}, 0, false, false, 0, 0, grantLifetimes{31536000, 31536000, 0}},
		{"own lifetime with refresh", map[string]any{}, 60, true, true, 0, time.Hour, grantLifetimes{60, 3600, 31536000}},
		{"own lifetime capped without refresh", map[string]any{}, 60, true, false, 0, time.Hour, grantLifetimes{60, 60, 0}},
		{"refresh_expires_in", map[string]any{"refresh_expires_in": 120.0}, 60, true, true, 0, 0, grantLifetimes{60, 60, 120}},
		{"zero refresh_expires_in", map[string]any{"refresh_expires_in": 0.0}, 60, true, true, 0, 0, grantLifetimes{60, 60, 31536000}},
		{"expires_in past the maximum", map[string]any{}, 1e10, true, true, 0, 0, grantLifetimes{315360000, 315360000, 31536000}},
		{"refresh_expires_in past the maximum", map[string]any{"refresh_expires_in": 1e30}, 60, true, true, 0, 0, grantLifetimes{60, 60, 315360000}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newInternalProxy(t, nil, func(o *ProxyOptions) {
				o.FallbackAccessTokenExpiry = c.fallback
				o.AccessTokenExpiry = c.own
			})
			if got := p.codeLifetimes(c.idp, c.expiresIn, c.hasExpiresIn, c.hasRefresh); got != c.want {
				t.Errorf("codeLifetimes = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestApplyRefresh(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_000_000, 0)
	in := func(d time.Duration) *float64 {
		v := pyTime(now.Add(d))
		return &v
	}
	// A Python proxy can store an expiry past any time.Duration, since
	// Python's int() has no limit.
	far := 1e20
	cases := []struct {
		name          string
		response      map[string]any
		refreshAt     *float64
		fallback, own time.Duration
		wantAccess    int64
		wantRefresh   int64
	}{
		{"expires_in", map[string]any{"expires_in": 60.0}, nil, 0, 0, 60, 31536000},
		{"fallback", map[string]any{}, nil, time.Minute, 0, 60, 31536000},
		{"default", map[string]any{}, nil, 0, 0, 3600, 31536000},
		{"own lifetime", map[string]any{"expires_in": 60.0}, nil, 0, time.Hour, 3600, 31536000},
		{"rotated with refresh_expires_in", map[string]any{"refresh_token": "new", "refresh_expires_in": 120.0}, nil, 0, 0, 3600, 120},
		{"rotated, keeps its expiry", map[string]any{"refresh_token": "new"}, in(time.Hour), 0, 0, 3600, 3600},
		{"rotated, fallback expiry", map[string]any{"refresh_token": "new"}, nil, 0, 0, 3600, 31536000},
		{"not rotated, keeps its expiry", map[string]any{}, in(time.Hour), 0, 0, 3600, 3600},
		{"expired refresh token", map[string]any{}, in(-time.Hour), 0, 0, 3600, 1},
		{"expires_in past the maximum", map[string]any{"expires_in": json.Number("1e30")}, nil, 0, 0, 315360000, 31536000},
		{"refresh_expires_in past the maximum", map[string]any{"refresh_token": "new", "refresh_expires_in": 1e10}, nil, 0, 0, 3600, 315360000},
		{"negative expires_in", map[string]any{"expires_in": -1e10}, nil, 0, 0, 0, 31536000},
		{"rotated, keeps an expiry past the maximum", map[string]any{"refresh_token": "new"}, &far, 0, 0, 3600, 315360000},
		{"not rotated, an expiry past the maximum", map[string]any{}, &far, 0, 0, 3600, 315360000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newInternalProxy(t, nil, func(o *ProxyOptions) {
				o.FallbackAccessTokenExpiry = c.fallback
				o.AccessTokenExpiry = c.own
				o.Now = func() time.Time { return now }
			})
			set := UpstreamTokenSet{RefreshTokenExpiresAt: c.refreshAt}
			_, l, _ := p.applyRefresh(&set, c.response, nil)
			if l.access != c.wantAccess || l.refresh != c.wantRefresh {
				t.Errorf("lifetimes = %+v, want access %d and refresh %d", l, c.wantAccess, c.wantRefresh)
			}
		})
	}
}

func TestRegisterClientDefaults(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil)
	b := &proxyBackend{p: p.Proxy}
	ctx := context.Background()
	native := &Client{ClientID: "native"}
	if err := b.RegisterClient(ctx, native); err != nil || native.ApplicationType != "native" {
		t.Fatalf("RegisterClient = %v, %+v", err, native)
	}
	stored, _, _ := p.clients.Get(ctx, "native")
	if len(stored.RedirectURIs) != 1 || stored.RedirectURIs[0] != placeholderRedirectURI {
		t.Errorf("redirect URIs = %v, want the placeholder", stored.RedirectURIs)
	}
	var regErr *RegistrationError
	if err := b.RegisterClient(ctx, &Client{ClientID: "web", ApplicationType: "web"}); !errors.As(err, &regErr) {
		t.Errorf("RegisterClient(web without redirects) = %v, want a registration error", err)
	}
	loopback := &Client{ClientID: "web", ApplicationType: "web", RedirectURIs: []string{"http://localhost:3000/cb"}}
	if err := b.RegisterClient(ctx, loopback); !errors.As(err, &regErr) {
		t.Errorf("RegisterClient(web with a loopback redirect) = %v, want a registration error", err)
	}
}

func TestStoredClientsThatCannotBeRead(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil)
	ctx := context.Background()
	if err := p.store.Put(ctx, collectionClients, "broken", json.RawMessage(`{"client_id": 7}`), store.NoExpiry); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.clients.Get(ctx, "broken"); err == nil {
		t.Error("Get decoded a client whose client_id is a number")
	}
	cases := []proxyClient{
		{Client: Client{ClientID: "c", JWKS: json.RawMessage("{")}},
		{Client: Client{ClientID: "c"}, CIMDDocument: func() {}},
	}
	for _, c := range cases {
		if err := p.clients.Put(ctx, "c", c, store.NoExpiry); err == nil {
			t.Errorf("Put stored %+v, which has no JSON form", c)
		}
	}
}

func TestRefreshLocksKeepTheMostRecentlyUsed(t *testing.T) {
	t.Parallel()
	var locks refreshLocks
	ctx := context.Background()
	for i := range maxRefreshLocks + 1 {
		unlock, _ := locks.lock(ctx, string(rune(i)))
		unlock()
		if i == maxRefreshLocks-1 {
			// Using the first lock again, before the last is added, keeps
			// it past the second.
			unlock, _ := locks.lock(ctx, string(rune(0)))
			unlock()
		}
	}
	_, first := locks.locks[string(rune(0))]
	_, second := locks.locks[string(rune(1))]
	if !first || second || len(locks.locks) != maxRefreshLocks {
		t.Errorf("first kept %v, second kept %v, %d locks", first, second, len(locks.locks))
	}
}

func TestRefreshLockWaitEndsWithTheRequest(t *testing.T) {
	t.Parallel()
	var locks refreshLocks
	unlock, _ := locks.lock(context.Background(), "grant")
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := locks.lock(ctx, "grant"); !errors.Is(err, context.Canceled) {
		t.Errorf("lock = %v, want context.Canceled", err)
	}
}

func TestUpstreamVerifyErrorSaysWhatFailed(t *testing.T) {
	t.Parallel()
	if got := (&upstreamVerifyError{errVerifier}).Error(); got != errVerifier.Error() {
		t.Errorf("Error = %q", got)
	}
}

// racingStore is a memory store where another request always deletes a
// record first, so this request's delete finds nothing.
type racingStore struct {
	*store.Memory
	collection string
}

func (s racingStore) Delete(ctx context.Context, collection, key string) (bool, error) {
	if collection == s.collection {
		return false, nil
	}
	return s.Memory.Delete(ctx, collection, key)
}

func TestTokenOperationsNeedRoutes(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil)
	unrouted, err := NewProxy(p.opts)
	if err != nil {
		t.Fatal(err)
	}
	b := &proxyBackend{p: unrouted}
	ctx := context.Background()
	if _, err := b.ExchangeAuthorizationCode(ctx, &Client{}, &AuthorizationCode{}); !errors.Is(err, errNoRoutes) {
		t.Errorf("ExchangeAuthorizationCode = %v", err)
	}
	if _, err := b.ExchangeRefreshToken(ctx, &Client{}, &RefreshToken{}, nil); !errors.Is(err, errNoRoutes) {
		t.Errorf("ExchangeRefreshToken = %v", err)
	}
	if _, ok := unrouted.ownTokenClaims("token", tokenUseAccess); ok {
		t.Error("ownTokenClaims accepted a token before routes")
	}
}

// grantCode is the code error a token operation failed with.
func grantCode(err error) string {
	var tokenErr *TokenError
	if errors.As(err, &tokenErr) {
		return tokenErr.Code + ": " + tokenErr.Description
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestExchangeAuthorizationCodeRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	code := &AuthorizationCode{Code: "code"}
	missing := newInternalProxy(t, nil)
	if got := grantCode((&proxyBackend{p: missing.Proxy}).exchangeOnly(ctx, code)); got != "invalid_grant: Authorization code not found" {
		t.Errorf("missing code: %s", got)
	}
	raced := newInternalProxy(t, nil, func(o *ProxyOptions) {
		o.Store = racingStore{store.NewMemory(), collectionCodes}
	})
	record := clientCode{Code: "code", ClientID: "client", IDPTokens: map[string]any{"access_token": "a"}}
	if err := raced.codes.Put(ctx, "code", record, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := grantCode((&proxyBackend{p: raced.Proxy}).exchangeOnly(ctx, code)); got != "invalid_grant: Authorization code already used" {
		t.Errorf("raced code: %s", got)
	}
}

// exchangeOnly redeems code for client "client".
func (b *proxyBackend) exchangeOnly(ctx context.Context, code *AuthorizationCode) error {
	_, err := b.ExchangeAuthorizationCode(ctx, &Client{ClientID: "client"}, code)
	return err
}

func TestExchangeRefreshTokenRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name    string
		handler http.HandlerFunc
		mutate  func(o *ProxyOptions)
		prepare func(t *testing.T, p *internalProxy, tokens *Token) string
		want    string
	}{
		{"not a JWT", nil, nil, func(*testing.T, *internalProxy, *Token) string { return "garbage" }, "invalid_grant: Invalid refresh token"},
		{"no jti mapping", nil, nil, func(_ *testing.T, p *internalProxy, _ *Token) string {
			token, _ := p.jwt().refreshToken("client", nil, "unknown", 60, nil, "grant")
			return token
		}, "invalid_grant: Refresh token mapping not found"},
		{"no grant", nil, nil, func(_ *testing.T, p *internalProxy, tokens *Token) string {
			_, _ = p.upstreamTokens.Delete(ctx, "grant")
			return tokens.RefreshToken
		}, "invalid_grant: Upstream token not found"},
		{"no upstream refresh token", nil, nil, func(_ *testing.T, p *internalProxy, tokens *Token) string {
			set, _, _ := p.upstreamTokens.Get(ctx, "grant")
			set.RefreshToken = nil
			_ = p.upstreamTokens.Put(ctx, "grant", set, time.Hour)
			return tokens.RefreshToken
		}, "invalid_grant: Refresh not supported for this token"},
		{"upstream refuses", answer(400, `{"error": "invalid_grant"}`), nil, nil, "invalid_grant: Upstream refresh token was rejected"},
		{"upstream fails", answer(500, ``), nil, nil, "oauth: the upstream token request failed: status 500"},
		{"upstream token already expired", answer(200, `{"access_token": "a", "expires_in": 0}`), nil, nil, "invalid_grant: Upstream access token has a non-positive expires_in"},
		{"grant ended meanwhile", nil, nil, nil, "invalid_grant: Grant was revoked"},
		{"refresh token used meanwhile", answer(200, `{"access_token": "a"}`), func(o *ProxyOptions) {
			o.Store = racingStore{store.NewMemory(), collectionRefreshTokens}
		}, nil, "invalid_grant: Refresh token already used"},
		// No handler: the upstream provider must not be asked.
		{"refresh token rotated while this request waited for the lock", nil, nil, func(_ *testing.T, p *internalProxy, tokens *Token) string {
			_, _ = p.refreshTokens.Delete(ctx, hashed(tokens.RefreshToken))
			return tokens.RefreshToken
		}, "invalid_grant: Refresh token already used"},
		{"refresh token cannot be read under the lock", nil, func(o *ProxyOptions) {
			o.Store = &nthGetFails{Memory: store.NewMemory(), collection: collectionRefreshTokens, n: 1}
		}, nil, errVerifier.Error()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var p *internalProxy
			handler := c.handler
			if c.name == "grant ended meanwhile" {
				handler = func(w http.ResponseWriter, r *http.Request) {
					_ = p.ended.Put(r.Context(), "grant", endedGrant{}, time.Hour)
					answer(200, `{"access_token": "a"}`)(w, r)
				}
			}
			mutate := c.mutate
			if mutate == nil {
				mutate = func(*ProxyOptions) {}
			}
			p = newInternalProxy(t, handler, mutate, func(o *ProxyOptions) {
				o.ExtraTokenParams = map[string]string{"audience": "api"}
			})
			tokens := p.seed(t, time.Hour)
			token := tokens.RefreshToken
			if c.prepare != nil {
				token = c.prepare(t, p, tokens)
			}
			_, err := (&proxyBackend{p: p.Proxy}).ExchangeRefreshToken(ctx, &Client{ClientID: "client"}, &RefreshToken{Token: token}, nil)
			if got := grantCode(err); got != c.want {
				t.Errorf("ExchangeRefreshToken = %q, want %q", got, c.want)
			}
		})
	}
}

// TestClientRefreshKeepsTheRotatedTokenWhenAHookPanics has the upstream
// provider rotate its refresh token and the claims hook panic. The
// refresh fails, and the rotated upstream refresh token is kept, since
// the one the proxy held before is spent.
func TestClientRefreshKeepsTheRotatedTokenWhenAHookPanics(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, answer(200, `{"access_token": "fresh", "expires_in": 3600, "refresh_token": "rotated"}`), func(o *ProxyOptions) {
		o.Hooks.ExtractUpstreamClaims = func(context.Context, map[string]any) (map[string]any, error) {
			panic("hook bug")
		}
	})
	tokens := p.seed(t, time.Hour)

	_, err := (&proxyBackend{p: p.Proxy}).ExchangeRefreshToken(context.Background(), &Client{ClientID: "client"}, &RefreshToken{Token: tokens.RefreshToken}, nil)

	set, _, _ := p.upstreamTokens.Get(context.Background(), "grant")
	if err == nil || set.RefreshToken == nil || *set.RefreshToken != "rotated" {
		t.Errorf("ExchangeRefreshToken = %v, and the grant holds %v", err, set.RefreshToken)
	}
}

func TestClientRefreshWaitEndsWithTheRequest(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil)
	tokens := p.seed(t, time.Hour)
	unlock, _ := p.locks.lock(context.Background(), "grant")
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := (&proxyBackend{p: p.Proxy}).ExchangeRefreshToken(ctx, &Client{ClientID: "client"}, &RefreshToken{Token: tokens.RefreshToken}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("ExchangeRefreshToken = %v, want the request's end", err)
	}
}

func TestTranslateScopesNeverReturnsNil(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil, func(o *ProxyOptions) {
		o.Hooks.TranslateScopesFromIDP = func([]string) []string { return nil }
	})
	if got, _ := p.translateScopes([]string{"read"}); got == nil || len(got) != 0 {
		t.Errorf("translateScopes = %#v, want an empty list", got)
	}
}

func TestRevocationEdgeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := newInternalProxy(t, nil, func(o *ProxyOptions) { o.UpstreamRevocationEndpoint = "http://[::1/revoke" })
	tokens := p.seed(t, time.Hour)
	p.verifier.set("upstream-access", "error")
	main := &proxyBackend{p: p.Proxy}
	if got, err := main.LoadAccessToken(ctx, tokens.AccessToken); got != nil || !errors.Is(err, errVerifier) {
		t.Errorf("LoadAccessToken = %v %v, want the verifier's error", got, err)
	}
	// A revocation goes ahead when the verifier cannot tell, and the
	// upstream revocation fails without failing it.
	if err := main.RevokeAccessToken(ctx, &fastmcp.VerifiedToken{Token: tokens.AccessToken, Claims: map[string]any{"jti": "x"}}); err != nil {
		t.Errorf("RevokeAccessToken = %v", err)
	}
	if err := p.revokeRefreshGrant(ctx, "garbage"); err != nil {
		t.Errorf("revokeRefreshGrant(garbage) = %v", err)
	}
	withoutGrant := func(jti string) string {
		token, _ := p.jwt().issue("client", nil, jti, 60, nil, map[string]any{"token_use": tokenUseRefresh})
		return token
	}
	if err := p.revokeRefreshGrant(ctx, withoutGrant("unmapped")); err != nil {
		t.Errorf("revokeRefreshGrant(unmapped) = %v", err)
	}
	refreshClaims, _ := p.jwt().verify(tokens.RefreshToken, tokenUseRefresh)
	refreshJTI, _ := refreshClaims["jti"].(string)
	if err := p.revokeRefreshGrant(ctx, withoutGrant(refreshJTI)); err != nil {
		t.Errorf("revokeRefreshGrant(mapped) = %v", err)
	}
	if _, ended, _ := p.ended.Get(ctx, "grant"); !ended {
		t.Error("a refresh token without a grant claim did not end the grant its jti maps to")
	}
}

// refreshing is a token endpoint that issues upstream access token
// "fresh", after running before.
func refreshing(before func(r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if before != nil {
			before(r)
		}
		answer(200, `{"access_token": "fresh", "expires_in": 3600}`)(w, r)
	}
}

func TestTransparentRefresh(t *testing.T) {
	t.Parallel()
	// Each case starts from a grant whose upstream access token,
	// "upstream-access", has expired, and whose refresh token the
	// provider redeems as its handler says.
	cases := []struct {
		name    string
		handler func(p **internalProxy) http.HandlerFunc
		answers map[string]string
		mutate  func(*ProxyOptions)
		want    string
	}{
		{
			"refreshed", func(**internalProxy) http.HandlerFunc { return refreshing(nil) },
			map[string]string{"fresh": "alice"},
			nil, "alice",
		},
		{
			"refreshed, the new token does not verify", func(**internalProxy) http.HandlerFunc { return refreshing(nil) },
			map[string]string{},
			nil, "refused",
		},
		{
			"refreshed, the verifier fails", func(**internalProxy) http.HandlerFunc { return refreshing(nil) },
			map[string]string{"fresh": "error"},
			nil, errVerifier.Error(),
		},
		{
			"refresh fails", func(**internalProxy) http.HandlerFunc { return answer(400, `{"error": "invalid_grant"}`) },
			map[string]string{},
			nil, "refused",
		},
		{"refresh fails, another replica refreshed", func(p **internalProxy) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				set, _, _ := (*p).upstreamTokens.Get(r.Context(), "grant")
				set.AccessToken = "theirs"
				_ = (*p).upstreamTokens.Put(r.Context(), "grant", set, time.Hour)
				answer(400, `{"error": "invalid_grant"}`)(w, r)
			}
		}, map[string]string{"theirs": "alice"}, nil, "alice"},
		{"refresh fails, another replica's token fails to verify", func(p **internalProxy) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				set, _, _ := (*p).upstreamTokens.Get(r.Context(), "grant")
				set.AccessToken = "theirs"
				_ = (*p).upstreamTokens.Put(r.Context(), "grant", set, time.Hour)
				answer(400, `{"error": "invalid_grant"}`)(w, r)
			}
		}, map[string]string{"theirs": "error"}, nil, errVerifier.Error()},
		{"refresh fails, the grant is gone", func(p **internalProxy) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				_, _ = (*p).upstreamTokens.Delete(r.Context(), "grant")
				answer(400, `{"error": "invalid_grant"}`)(w, r)
			}
		}, map[string]string{}, nil, "refused"},
		{"grant ended meanwhile", func(p **internalProxy) http.HandlerFunc {
			return refreshing(func(r *http.Request) {
				_ = (*p).ended.Put(r.Context(), "grant", endedGrant{}, time.Hour)
			})
		}, map[string]string{"fresh": "alice"}, nil, "refused"},
		{"grant ended meanwhile, the old token still verifies", func(p **internalProxy) http.HandlerFunc {
			return refreshing(func(r *http.Request) {
				_ = (*p).endGrant(r.Context(), "grant")
			})
		}, map[string]string{"upstream-access": "old", "fresh": "alice"}, func(o *ProxyOptions) { o.TokenExpiryThreshold = time.Minute }, "refused"},
		{
			"claims cannot be extracted", func(**internalProxy) http.HandlerFunc { return refreshing(nil) },
			map[string]string{"fresh": "alice"},
			func(o *ProxyOptions) {
				o.Hooks.ExtractUpstreamClaims = func(context.Context, map[string]any) (map[string]any, error) {
					return nil, errors.New("no claims")
				}
			}, "alice",
		},
		{
			"old token still verifies, the verifier fails under the lock", func(**internalProxy) http.HandlerFunc { return refreshing(nil) },
			map[string]string{"upstream-access": "error"},
			nil, errVerifier.Error(),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var p *internalProxy
			mutate := c.mutate
			if mutate == nil {
				mutate = func(*ProxyOptions) {}
			}
			p = newInternalProxy(t, c.handler(&p), mutate)
			tokens := p.seed(t, -time.Minute)
			for token, answer := range c.answers {
				p.verifier.set(token, answer)
			}
			if got := p.subject(context.Background(), tokens.AccessToken); got != c.want {
				t.Errorf("loadAccessToken = %q, want %q", got, c.want)
			}
		})
	}
}

func TestTransparentRefreshWithinTheThreshold(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, refreshing(nil), func(o *ProxyOptions) { o.TokenExpiryThreshold = time.Hour })
	tokens := p.seed(t, time.Minute)
	p.verifier.set("upstream-access", "old")
	p.verifier.set("fresh", "new")
	if got := p.subject(context.Background(), tokens.AccessToken); got != "new" {
		t.Errorf("loadAccessToken = %q, want the refreshed token's subject", got)
	}
}

func TestTransparentRefreshReportsStoreFailures(t *testing.T) {
	t.Parallel()
	// The second read of the grant, under the lock, fails.
	s := &nthGetFails{Memory: store.NewMemory(), collection: collectionUpstreamTokens, n: 2}
	p := newInternalProxy(t, refreshing(nil), func(o *ProxyOptions) { o.Store = s })
	tokens := p.seed(t, -time.Minute)
	if got := p.subject(context.Background(), tokens.AccessToken); got != "refused" {
		t.Errorf("loadAccessToken = %q, want refused", got)
	}
}

// nthGetFails is a memory store whose nth read of a collection fails.
type nthGetFails struct {
	*store.Memory
	mu         sync.Mutex
	collection string
	n, gets    int
}

func (s *nthGetFails) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if collection == s.collection {
		s.mu.Lock()
		s.gets++
		fail := s.gets == s.n
		s.mu.Unlock()
		if fail {
			return nil, false, errVerifier
		}
	}
	return s.Memory.Get(ctx, collection, key)
}

func TestTransparentRefreshWaitEndsWithTheRequest(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil)
	tokens := p.seed(t, -time.Minute)
	unlock, _ := p.locks.lock(context.Background(), "grant")
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := p.subject(ctx, tokens.AccessToken); got != context.Canceled.Error() {
		t.Errorf("loadAccessToken = %q, want the request's end", got)
	}
}

func TestTransparentRefreshUsesAGrantAnotherRequestRefreshed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		answer, want string
	}{
		{"alice", "alice"},
		{"error", errVerifier.Error()},
	}
	for _, c := range cases {
		t.Run(c.answer, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := newInternalProxy(t, nil)
				tokens := p.seed(t, -time.Minute)
				p.verifier.set("theirs", c.answer)
				unlock, _ := p.locks.lock(context.Background(), "grant")
				result := make(chan string)
				go func() { result <- p.subject(context.Background(), tokens.AccessToken) }()
				// The request waits for the lock while the other refreshes.
				synctest.Wait()
				set, _, _ := p.upstreamTokens.Get(context.Background(), "grant")
				set.AccessToken, set.ExpiresAt = "theirs", pyTime(time.Now().Add(time.Hour))
				_ = p.upstreamTokens.Put(context.Background(), "grant", set, time.Hour)
				unlock()
				if got := <-result; got != c.want {
					t.Errorf("loadAccessToken = %q, want %q", got, c.want)
				}
			})
		})
	}
}

func TestVerifiedTokenGetsUpstreamClaims(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil)
	p.verifier.set("upstream-access", "alice")
	refresh := "r"
	set := UpstreamTokenSet{UpstreamTokenID: "grant", AccessToken: "upstream-access", RefreshToken: &refresh, ExpiresAt: pyTime(time.Now().Add(time.Hour)), UpstreamClaims: map[string]any{"org": "acme"}}
	ctx := context.Background()
	_ = p.upstreamTokens.Put(ctx, "grant", set, time.Hour)
	tokens, _ := p.issueTokens(ctx, p.jwt(), "client", nil, "grant", grantLifetimes{access: 60, refresh: 60}, nil, false)
	verified, err := p.loadAccessToken(ctx, tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if upstream, _ := verified.Claims["upstream_claims"].(map[string]any); upstream["org"] != "acme" {
		t.Errorf("loadAccessToken = %+v %v, want the grant's upstream claims", verified, err)
	}
}

// nthPutFails is a memory store whose nth write to a collection fails.
type nthPutFails struct {
	*store.Memory
	mu         sync.Mutex
	collection string
	n, puts    int
}

func (s *nthPutFails) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	if collection == s.collection {
		s.mu.Lock()
		s.puts++
		fail := s.puts == s.n
		s.mu.Unlock()
		if fail {
			return errVerifier
		}
	}
	return s.Memory.Put(ctx, collection, key, value, ttl)
}

func TestProxyStoreFailuresBetweenSteps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name  string
		store store.Store
		run   func(p *internalProxy) error
	}{
		{"exchange reads the code it loaded", &nthGetFails{Memory: store.NewMemory(), collection: collectionCodes, n: 1}, func(p *internalProxy) error {
			_ = p.codes.Put(ctx, "code", clientCode{Code: "code", ClientID: "client"}, time.Minute)
			return (&proxyBackend{p: p.Proxy}).exchangeOnly(ctx, &AuthorizationCode{Code: "code"})
		}},
		{"issuing stores the refresh token's jti", &nthPutFails{Memory: store.NewMemory(), collection: collectionJTIMappings, n: 2}, func(p *internalProxy) error {
			_, err := p.issueTokens(ctx, p.jwt(), "client", nil, "grant", grantLifetimes{access: 60, refresh: 60}, nil, true)
			return err
		}},
		{"renewal reads the registration", &nthGetFails{Memory: store.NewMemory(), collection: collectionClients, n: 1}, func(p *internalProxy) error {
			return p.renewRegistration(ctx, "client")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newInternalProxy(t, nil, func(o *ProxyOptions) {
				o.Store = c.store
				o.ClientRegistrationTTL = time.Hour
			})
			if err := c.run(p); !errors.Is(err, errVerifier) {
				t.Errorf("err = %v, want the store's failure", err)
			}
		})
	}
}

func TestRegisterClientChecksPatterns(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, nil, func(o *ProxyOptions) { o.AllowedClientRedirectURIs = []string{} })
	err := (&proxyBackend{p: p.Proxy}).RegisterClient(context.Background(), &Client{ClientID: "c", RedirectURIs: []string{"http://localhost:3000/cb"}})
	var regErr *RegistrationError
	if !errors.As(err, &regErr) || regErr.Code != "invalid_redirect_uri" {
		t.Errorf("RegisterClient = %v, want invalid_redirect_uri", err)
	}
}

func TestProxyDoesNotFollowUpstreamRedirects(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	if _, err := p.upstream.fetchToken(context.Background(), p.opts.UpstreamTokenEndpoint, nil); !errors.Is(err, errUpstream) {
		t.Errorf("fetchToken = %v, want errUpstream", err)
	}
}

func TestRevokeUpstreamWithoutAnEndpoint(t *testing.T) {
	t.Parallel()
	p := newInternalProxy(t, func(http.ResponseWriter, *http.Request) {
		t.Error("the proxy called a revocation endpoint it does not have")
	})
	p.revokeUpstream(context.Background(), "token")
}
