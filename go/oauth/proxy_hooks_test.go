package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// staticVerifier refuses every token, for a proxy that never verifies
// one.
type staticVerifier struct{}

func (staticVerifier) VerifyToken(context.Context, string) (*fastmcp.VerifiedToken, error) {
	return nil, fastmcp.ErrInvalidToken
}

func (staticVerifier) RequiredScopes() []string { return nil }

func TestNewProxyRefusesOptions(t *testing.T) {
	t.Parallel()
	valid := func() oauth.ProxyOptions {
		const idp = "https://idp.example"
		return oauth.ProxyOptions{
			UpstreamAuthorizationEndpoint: idp + "/authorize",
			UpstreamTokenEndpoint:         idp + "/token",
			UpstreamClientID:              "upstream-client",
			UpstreamClientSecret:          "secret",
			TokenVerifier:                 staticVerifier{},
			BaseURL:                       "https://mcp.example",
			Store:                         store.NewMemory(),
			Consent:                       oauth.ConsentExternal,
			AllowedClientRedirectURIs:     []string{"http://localhost:*"},
			Logger:                        quiet,
		}
	}
	cases := []struct {
		name   string
		mutate func(*oauth.ProxyOptions)
		says   string
	}{
		{"no upstream endpoints", func(o *oauth.ProxyOptions) { o.UpstreamTokenEndpoint = "" }, "UpstreamTokenEndpoint"},
		{"no upstream client", func(o *oauth.ProxyOptions) { o.UpstreamClientID = "" }, "UpstreamClientID"},
		{"no verifier", func(o *oauth.ProxyOptions) { o.TokenVerifier = nil }, "TokenVerifier"},
		{"no store", func(o *oauth.ProxyOptions) { o.Store = nil }, "Store"},
		{"negative TTL", func(o *oauth.ProxyOptions) { o.ClientRegistrationTTL = -time.Second }, "ClientRegistrationTTL"},
		{"unknown consent mode", func(o *oauth.ProxyOptions) { o.Consent = oauth.ConsentDisabled + 1 }, "unknown Consent mode"},
		{"any redirect URI without consent", func(o *oauth.ProxyOptions) { o.AllowedClientRedirectURIs = nil }, "AllowedClientRedirectURIs"},
		{"any redirect URI with consent disabled", func(o *oauth.ProxyOptions) {
			o.AllowedClientRedirectURIs = nil
			o.Consent = oauth.ConsentDisabled
		}, "InsecureAllowAnyClientRedirectURI"},
		{"auth method", func(o *oauth.ProxyOptions) { o.UpstreamAuthMethod = "private_key_jwt" }, "UpstreamAuthMethod"},
		{"no signing key", func(o *oauth.ProxyOptions) { o.UpstreamClientSecret = "" }, "JWT signing key"},
		{"bad base URL", func(o *oauth.ProxyOptions) { o.BaseURL = "ftp://mcp.example" }, "BaseURL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := valid()
			c.mutate(&opts)
			_, err := oauth.NewProxy(opts)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("NewProxy = %v, want an error about %s", err, c.says)
			}
		})
	}
}

func TestProxyAuthenticatesUpstreamAsConfigured(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*oauth.ProxyOptions)
	}{
		{"basic", func(*oauth.ProxyOptions) {}},
		{"post", func(o *oauth.ProxyOptions) { o.UpstreamAuthMethod = "client_secret_post" }},
		{"none", func(o *oauth.ProxyOptions) {
			o.UpstreamClientSecret = ""
			o.UpstreamAuthMethod = ""
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, c.mutate)
			if c.name != "none" {
				f.idp.RequireClient("upstream-client", "upstream-secret")
			}
			if _, tokens := f.login(); f.verify(tokens.AccessToken) != "alice" {
				t.Error("the flow did not finish")
			}
		})
	}
}

func TestProxyTranslatesScopesFromTheProvider(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.RequiredScopes = []string{"read"}
		o.Hooks.TranslateScopesFromIDP = func(scopes []string) []string {
			return []string{"translated:" + strings.Join(scopes, ",")}
		}
	})
	clientID, tokens := f.login()
	if tokens.Scope != "translated:read" {
		t.Errorf("scope = %q, want the translated scope", tokens.Scope)
	}
	if refreshed := f.refresh(clientID, tokens.RefreshToken); refreshed.Scope != "translated:read" {
		t.Errorf("refreshed scope = %q", refreshed.Scope)
	}
}

func TestProxyCarriesUpstreamClaims(t *testing.T) {
	t.Parallel()
	refreshes := 0
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.AccessTokenExpiry = 24 * time.Hour
		o.Hooks.ExtractUpstreamClaims = func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{"refreshes": refreshes}, nil
		}
		o.Hooks.PrepareScopesForUpstreamRefresh = func(scopes []string) []string {
			refreshes++
			return scopes
		}
	})
	_, tokens := f.login()
	claims, _ := claimsOf(t, tokens.AccessToken)["upstream_claims"].(map[string]any)
	if claims["refreshes"] != 0.0 {
		t.Errorf("token's upstream_claims = %v", claims)
	}
	f.clock.advance(2 * time.Hour)
	f.idp.SetTokenOptions(authtest.TokenOptions{Claims: map[string]any{"exp": f.clock.Now().Add(time.Hour).Unix()}})
	verified, err := f.proxy.VerifyToken(context.Background(), tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	upstream, _ := verified.Claims["upstream_claims"].(map[string]any)
	if got := upstream["refreshes"]; got != 1 {
		t.Errorf("verified upstream_claims refreshes = %v, want the latest refresh's 1", got)
	}
}

func TestProxyFailsTheExchangeWhenClaimsCannotBeCarried(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		claim func(context.Context, map[string]any) (map[string]any, error)
	}{
		{"hook fails", func(context.Context, map[string]any) (map[string]any, error) { return nil, errors.New("no claims") }},
		{"claims are not JSON", func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{"f": func() {}}, nil
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.Hooks.ExtractUpstreamClaims = c.claim })
			clientID := f.registerClient()
			if got := f.exchange(clientID, f.code(clientID)); got.status != http.StatusInternalServerError {
				t.Errorf("exchange = %d %s, want 500", got.status, got.raw)
			}
		})
	}
}

func TestProxyRefreshFailsWhenClaimsCannotBeExtracted(t *testing.T) {
	t.Parallel()
	calls := 0
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Hooks.ExtractUpstreamClaims = func(context.Context, map[string]any) (map[string]any, error) {
			calls++
			if calls > 1 {
				return nil, errors.New("no claims")
			}
			return nil, nil
		}
	})
	clientID, tokens := f.login()
	if got := f.refresh(clientID, tokens.RefreshToken); got.status != http.StatusInternalServerError {
		t.Errorf("refresh = %d %s, want 500", got.status, got.raw)
	}
	if got := f.refresh(clientID, tokens.RefreshToken); got.status != http.StatusInternalServerError {
		t.Errorf("the refresh token was used up by a failed refresh: %s", got.raw)
	}
}

func TestProxyHooksWrapAuthorizationAndRoutes(t *testing.T) {
	t.Parallel()
	var mcpPath, resource string
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Hooks.Authorize = func(ctx context.Context, client *oauth.Client, params oauth.AuthorizationParams, next func(context.Context, *oauth.Client, oauth.AuthorizationParams) (string, error)) (string, error) {
			params.State = "hooked-" + params.State
			return next(ctx, client, params)
		}
		o.Hooks.SetMCPPath = func(path, url string) { mcpPath, resource = path, url }
		o.Hooks.Routes = func(_ string, routes []fastmcp.AuthRoute) []fastmcp.AuthRoute {
			return append(routes, fastmcp.AuthRoute{Path: "/consent", Handler: http.NotFoundHandler()})
		}
	})
	if got := f.authorize(f.registerClient()).Query().Get("state"); got != "hooked-client-state" {
		t.Errorf("state = %q, want the hook's", got)
	}
	if mcpPath != "/mcp" || resource != "http://localhost:8000/mcp" {
		t.Errorf("SetMCPPath got %q %q", mcpPath, resource)
	}
	if rec := f.do(http.MethodGet, "/consent", nil); rec.Code != http.StatusNotFound || rec.Body.String() != "404 page not found\n" {
		t.Errorf("/consent = %d %q, want the hook's route", rec.Code, rec.Body.String())
	}
}

// idTokenFixture is a proxy that verifies the provider's ID tokens, as
// OIDCProxy's VerifyIDToken does, and requires scope "read".
func idTokenFixture(t *testing.T) *proxyFixture {
	t.Helper()
	return newProxyFixture(t, func(o *oauth.ProxyOptions) {
		verifier, err := auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:  strings.Replace(o.UpstreamTokenEndpoint, "/token", "/jwks", 1),
			Issuer:   []string{strings.TrimSuffix(o.UpstreamTokenEndpoint, "/token")},
			Audience: []string{"upstream-client"},
			Logger:   quiet,
		})
		if err != nil {
			t.Fatal(err)
		}
		o.TokenVerifier = verifier
		o.RequiredScopes = []string{"read"}
		o.Hooks.VerificationToken = func(set *oauth.UpstreamTokenSet) string {
			token, _ := set.RawTokenData["id_token"].(string)
			return token
		}
		o.Hooks.AlternateVerification = true
	})
}

func TestProxyCanVerifyTheIDToken(t *testing.T) {
	t.Parallel()
	f := idTokenFixture(t)
	f.idp.SetTokenOptions(authtest.TokenOptions{Scope: "read write"})
	_, tokens := f.login()
	verified, err := f.proxy.VerifyToken(context.Background(), tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(verified.Token, ".") != 2 || claimsOf(t, verified.Token)["aud"] != nil || strings.Join(verified.Scopes, " ") != "read write" {
		t.Errorf("verified = %+v, want the upstream access token and its scopes", verified)
	}
}

func TestProxyChecksRequiredScopesTheIDTokenCannotHave(t *testing.T) {
	t.Parallel()
	f := idTokenFixture(t)
	f.idp.SetTokenOptions(authtest.TokenOptions{Scope: "write"})
	_, tokens := f.login()
	if got := f.verify(tokens.AccessToken); got != "refused" {
		t.Errorf("verify = %q, want refused for lacking scope read", got)
	}
}

func TestProxyRefusesAGrantWithoutAVerificationToken(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Hooks.VerificationToken = func(*oauth.UpstreamTokenSet) string { return "" }
	})
	_, tokens := f.login()
	if got := f.verify(tokens.AccessToken); got != "refused" {
		t.Errorf("verify = %q, want refused", got)
	}
}

// A scope hook that panics during a code exchange fails the exchange.
func TestScopeHookPanicFailsTheCodeExchange(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Hooks.TranslateScopesFromIDP = func([]string) []string { panic("hook") }
	})
	clientID := f.registerClient()
	if tokens := f.exchange(clientID, f.code(clientID)); tokens.status != http.StatusInternalServerError {
		t.Errorf("exchange = %d %s", tokens.status, tokens.raw)
	}
}
