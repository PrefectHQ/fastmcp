package oauth_test

import (
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// attackerRedirect is where an attacker wants a victim's code sent.
const attackerRedirect = "https://evil.example/cb"

// authorizeTo is an authorization request for clientID that sends the
// code to redirect.
func authorizeTo(clientID, redirect string) string {
	return "/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirect},
		"code_challenge":        {challengeOf(testVerifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"x"},
	}.Encode()
}

// TestProxyPatternsStopAConfusedDeputy has an attacker try to get a
// victim's code sent to their own redirect URI, through a client they
// register or through the upstream client ID, which is public. With
// redirect patterns, which a proxy without a consent page needs, both are
// refused before the victim reaches the upstream provider.
func TestProxyPatternsStopAConfusedDeputy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		method string
		target string
		body   any
	}{
		{"registering the attacker's redirect URI", http.MethodPost, "/register", `{"redirect_uris": ["` + attackerRedirect + `"]}`},
		{"authorizing the upstream client ID to it", http.MethodGet, authorizeTo("upstream-client", attackerRedirect), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
				o.AllowedClientRedirectURIs = []string{"http://localhost:*"}
				o.InsecureAllowAnyClientRedirectURI = false
			})

			rec := f.do(c.method, c.target, c.body)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("got %d %s, want 400", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestProxyCallbackErrorConsumesTheTransaction sends the upstream
// provider's error for one transaction twice. The first goes on to the
// client; the second finds no transaction, so the callback cannot be used
// to redirect a browser again and again.
func TestProxyCallbackErrorConsumesTheTransaction(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	state := f.upstreamRedirect(f.registerClient()).Query().Get("state")
	callback := "/auth/callback?" + url.Values{"state": {state}, "error": {"access_denied"}}.Encode()

	first := f.do(http.MethodGet, callback, nil)
	second := f.do(http.MethodGet, callback, nil)

	if first.Code != http.StatusFound || second.Code != http.StatusBadRequest || second.Header().Get("Location") != "" {
		t.Errorf("got %d then %d %q, want a redirect and then an error page", first.Code, second.Code, second.Header().Get("Location"))
	}
}

// TestProxyRefreshesUpstreamOnceForConcurrentRefreshes sends several
// refreshes of one refresh token at once. One rotates it, with one
// refresh at the upstream provider; the others are refused without
// presenting the upstream refresh token again, which a provider with
// reuse detection would take as a replay.
func TestProxyRefreshesUpstreamOnceForConcurrentRefreshes(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID, tokens := f.login()
	before := f.idp.Requests(f.idp.TokenURL())
	results := make([]proxyTokens, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = f.refresh(clientID, tokens.RefreshToken) })
	}
	wg.Wait()

	rotated := 0
	for _, r := range results {
		if r.AccessToken != "" {
			rotated++
		}
	}
	if requests := f.idp.Requests(f.idp.TokenURL()) - before; requests != 1 || rotated != 1 {
		t.Errorf("%d upstream refreshes and %d rotations, want 1 of each", requests, rotated)
	}
}

// TestProxyRefusesACodeAnotherProxyIssued has two proxies for two MCP
// servers share a store and an upstream app. A code one issued cannot be
// redeemed at the other, even when the token request names the first
// one's resource.
func TestProxyRefusesACodeAnotherProxyIssued(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		resource string
	}{
		{"without a resource", ""},
		{"naming the issuing proxy's resource", "http://localhost:8000/mcp"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newProxyFixture(t)
			b := siblingProxy(t, a, "http://localhost:9000")
			clientID := a.registerClient()
			form := codeExchange(a.code(clientID))
			form.Set("client_id", clientID)
			if c.resource != "" {
				form.Set("resource", c.resource)
			}

			tokens := b.token(form)

			if tokens.Error != "invalid_grant" {
				t.Errorf("got %d %s, want invalid_grant", tokens.status, tokens.raw)
			}
		})
	}
}

// siblingProxy returns a proxy at baseURL that shares f's store, upstream
// provider, and options.
func siblingProxy(t *testing.T, f *proxyFixture, baseURL string) *proxyFixture {
	t.Helper()
	opts := f.opts
	opts.BaseURL = baseURL
	p, err := oauth.NewProxy(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &proxyFixture{t: t, idp: f.idp, proxy: p, store: f.store, clock: f.clock, handler: serveRoutes(p.Routes("/mcp")), opts: opts}
}
