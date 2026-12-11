package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func TestProxySendsTheUserUpstreamWithItsOwnCallbackAndPKCE(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	upstream := f.upstreamRedirect(f.registerClient())
	q := upstream.Query()
	if upstream.Scheme+"://"+upstream.Host+upstream.Path != f.idp.AuthorizeURL() {
		t.Errorf("upstream = %s, want the provider's authorization endpoint", upstream)
	}
	want := map[string]string{
		"response_type":         "code",
		"client_id":             "upstream-client",
		"redirect_uri":          "http://localhost:8000/auth/callback",
		"code_challenge_method": "S256",
		"resource":              "http://localhost:8000/mcp",
	}
	for name, value := range want {
		if q.Get(name) != value {
			t.Errorf("%s = %q, want %q", name, q.Get(name), value)
		}
	}
	if q.Get("code_challenge") == challengeOf(testVerifier) || q.Get("state") == "client-state" {
		t.Errorf("upstream = %s, want the proxy's own challenge and state", upstream)
	}
}

func TestProxyUpstreamRequestOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*oauth.ProxyOptions)
		param  string
		want   string
	}{
		{"skip PKCE forwarding", func(o *oauth.ProxyOptions) { o.SkipPKCEForwarding = true }, "code_challenge", ""},
		{"skip resource forwarding", func(o *oauth.ProxyOptions) { o.SkipResourceForwarding = true }, "resource", ""},
		{"extra parameter", func(o *oauth.ProxyOptions) { o.ExtraAuthorizeParams = map[string]string{"prompt": "consent"} }, "prompt", "consent"},
		{"extra parameter replaces one", func(o *oauth.ProxyOptions) { o.ExtraAuthorizeParams = map[string]string{"response_type": "token"} }, "response_type", "token"},
		{"required scopes", func(o *oauth.ProxyOptions) { o.RequiredScopes = []string{"openid", "email"} }, "scope", "openid email"},
		{"endpoint with a query", func(o *oauth.ProxyOptions) { o.UpstreamAuthorizationEndpoint += "?tenant=t" }, "tenant", "t"},
		{"hook", func(o *oauth.ProxyOptions) {
			o.Hooks.BuildUpstreamAuthorizeURL = func(txn oauth.ProxyTransaction, build func(oauth.ProxyTransaction) string) string {
				return build(txn) + "&hooked=" + txn.ClientID[:0] + "yes"
			}
		}, "hooked", "yes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, c.mutate)
			if got := f.upstreamRedirect(f.registerClient()).Query().Get(c.param); got != c.want {
				t.Errorf("%s = %q, want %q", c.param, got, c.want)
			}
		})
	}
}

func TestProxyFinishesTheFlowWithoutPKCEForwarding(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.SkipPKCEForwarding = true })
	if _, tokens := f.login(); f.verify(tokens.AccessToken) != "alice" {
		t.Error("the flow did not finish")
	}
}

func TestProxyCallbackSendsTheClientItsCodeAndState(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	redirect := f.authorize(f.registerClient())
	q := redirect.Query()
	if !strings.HasPrefix(redirect.String(), testRedirect+"?") || q.Get("state") != "client-state" || q.Get("iss") != "http://localhost:8000/" || q.Get("code") == "" {
		t.Errorf("redirect = %s", redirect)
	}
}

func TestProxyCallbackForwardsUpstreamErrors(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	state := f.upstreamRedirect(f.registerClient()).Query().Get("state")
	rec := f.do(http.MethodGet, "/auth/callback?"+url.Values{"state": {state}, "error": {"access_denied"}, "error_description": {"no"}}.Encode(), nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	q := location.Query()
	if rec.Code != http.StatusFound || q.Get("error") != "access_denied" || q.Get("error_description") != "no" || q.Get("state") != "client-state" {
		t.Errorf("callback = %d %s", rec.Code, location)
	}
}

func TestProxyCallbackRefusesBadRequests(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		query  url.Values
		status int
		says   string
	}{
		{"neither code nor error", url.Values{"state": {"x"}}, http.StatusBadRequest, "Missing authorization code"},
		{"unknown transaction", url.Values{"state": {"x"}, "code": {"c"}}, http.StatusBadRequest, "Invalid or expired authorization transaction"},
		{"no transaction", url.Values{"code": {"c"}}, http.StatusBadRequest, "Invalid or expired authorization transaction"},
		{"error without a transaction", url.Values{"error": {"access_denied"}, "error_description": {"<script>x</script>"}}, http.StatusBadRequest, "&lt;script&gt;"},
		{"error without a description", url.Values{"error": {"access_denied"}}, http.StatusBadRequest, "Unknown error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t)
			rec := f.do(http.MethodGet, "/auth/callback?"+c.query.Encode(), nil)
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.says) || rec.Header().Get("X-Frame-Options") != "DENY" {
				t.Errorf("callback = %d %s, want %d saying %q", rec.Code, rec.Body.String(), c.status, c.says)
			}
		})
	}
}

func TestProxyCallbackRechecksTheClientRedirect(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		query url.Values
	}{
		{"code", url.Values{"code": {"c"}}},
		{"error", url.Values{"error": {"access_denied"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.AllowedClientRedirectURIs = []string{"http://localhost:*"} })
			txn := `{"txn_id": "t", "client_id": "c", "client_redirect_uri": "https://evil.example/cb", "client_state": "s", "scopes": []}`
			if err := f.store.Put(context.Background(), "mcp-oauth-transactions", "t", json.RawMessage(txn), store.NoExpiry); err != nil {
				t.Fatal(err)
			}
			c.query.Set("state", "t")
			rec := f.do(http.MethodGet, "/auth/callback?"+c.query.Encode(), nil)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid redirect URI") {
				t.Errorf("callback = %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestProxyCallbackHidesTheUpstreamFailure(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	callback := f.callbackFor(f.upstreamRedirect(f.registerClient()))
	f.idp.SetFault(authtest.ErrorBody)
	rec := f.do(http.MethodGet, callback, nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "the provider failed") {
		t.Errorf("callback = %d %s, want 500 without the provider's text", rec.Code, rec.Body.String())
	}
}

func TestProxyCallbackSendsTokenParameters(t *testing.T) {
	t.Parallel()
	var exchanged []string
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.ExtraTokenParams = map[string]string{"audience": "api"}
		o.Hooks.PrepareScopesForTokenExchange = func(scopes []string) []string {
			exchanged = scopes
			return []string{"openid"}
		}
	})
	if _, tokens := f.login(); tokens.AccessToken == "" || exchanged == nil {
		t.Errorf("tokens = %s, hook saw %v", tokens.raw, exchanged)
	}
}
