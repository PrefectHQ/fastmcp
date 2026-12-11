package providers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func auth0Proxy(t *testing.T, tenant *vendorIDP, mutate ...func(*providers.Auth0Options)) *routeServer {
	t.Helper()
	opts := providers.Auth0Options{
		ConfigURL: tenant.Issuer + ".well-known/openid-configuration",
		Audience:  "https://api.example.com",
		Proxy:     proxyOptions(),
	}
	for _, m := range mutate {
		m(&opts)
	}
	proxy, err := providers.NewAuth0(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return newRouteServer(t, proxy)
}

func TestAuth0Defaults(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	s := auth0Proxy(t, tenant)
	if got := s.provider.RequiredScopes(); !slices.Equal(got, []string{"openid"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Query().Get("audience"); got != "https://api.example.com" {
		t.Errorf("audience = %q", got)
	}
	if !strings.HasPrefix(upstream.String(), tenant.Issuer+"authorize") {
		t.Errorf("upstream = %s", upstream)
	}
}

func TestAuth0Login(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	tenant.SetTokenOptions(authtest.TokenOptions{Audience: "https://api.example.com", Scope: "openid profile"})
	s := auth0Proxy(t, tenant, func(o *providers.Auth0Options) { o.RequiredScopes = []string{"openid", "profile"} })
	tokens := s.login(nil)
	if got := verify(s.provider, tokens.AccessToken); got != "alice" {
		t.Errorf("verify = %q (%s)", got, tokens.raw)
	}
}

func TestAuth0RefusesAnotherAudience(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	s := auth0Proxy(t, tenant)
	token := tenant.Token(map[string]any{"aud": "https://other.example.com", "scope": "openid"})
	if got := verify(s.provider, token); got != "refused" {
		t.Errorf("verify = %q", got)
	}
}

func TestAuth0NeedsAnAudience(t *testing.T) {
	t.Parallel()
	_, err := providers.NewAuth0(t.Context(), providers.Auth0Options{ConfigURL: "https://tenant.example.com/.well-known/openid-configuration", Proxy: proxyOptions()})
	if err == nil || !strings.Contains(err.Error(), "Audience") {
		t.Errorf("err = %v", err)
	}
}
