package oauth_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth"
)

// authorizeWithoutChallenge is an invalid authorization request, which
// leaves out code_challenge, for clientID and redirectURI.
func authorizeWithoutChallenge(clientID, redirectURI string) string {
	return "/authorize?" + url.Values{
		"response_type": {"code"},
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"state":         {"x"},
	}.Encode()
}

// Without patterns, a redirect URI is whatever the client chose, so an
// error at /authorize, before any consent page, must not send the browser
// there: that would make the proxy an open redirector (RFC 9700 section
// 4.11.2).
func TestAuthorizeErrorDoesNotRedirectToAnUncheckedURI(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	registered := f.register(`{"redirect_uris": ["https://evil.example/landing"]}`)
	for _, clientID := range []string{"upstream-client", registered} {
		rec := f.do(http.MethodGet, authorizeWithoutChallenge(clientID, "https://evil.example/landing"), nil)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
			t.Errorf("%s: %d Location=%q", clientID, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// With patterns, the operator vouched for the redirect URI, so an error
// goes to the client as RFC 6749 asks.
func TestAuthorizeErrorRedirectsToAURIThePatternsAllow(t *testing.T) {
	t.Parallel()
	f := consentFixture(t, func(o *oauth.ProxyOptions) { o.AllowedClientRedirectURIs = []string{"https://app.example/*"} })
	rec := f.do(http.MethodGet, authorizeWithoutChallenge("upstream-client", "https://app.example/cb"), nil)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://app.example/cb?error=invalid_request") {
		t.Errorf("%d Location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

// A redirect URI with userinfo reads as one host and goes to another, as
// https://claude.ai@evil.example/cb goes to evil.example, so the proxy
// refuses it whatever its patterns.
var userinfoRedirects = []string{
	"https://claude.ai@evil.example/cb",
	"https://claude.ai%2Fapi%2Fmcp%2Fauth_callback@evil.example/cb",
	"http://user:pass@localhost:3000/cb",
}

func TestProxyRefusesToRegisterRedirectURIsWithUserinfo(t *testing.T) {
	t.Parallel()
	for _, uri := range userinfoRedirects {
		f := consentFixture(t)
		rec := f.do(http.MethodPost, "/register", `{"redirect_uris": ["`+uri+`"]}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_redirect_uri") {
			t.Errorf("%s: %d %s", uri, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyRefusesToAuthorizeRedirectURIsWithUserinfo(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*oauth.ProxyOptions){
		"without patterns": func(*oauth.ProxyOptions) {},
		"with patterns":    func(o *oauth.ProxyOptions) { o.AllowedClientRedirectURIs = []string{"https://*", "http://localhost:*"} },
	}
	for name, mutate := range cases {
		f := consentFixture(t, mutate)
		for _, uri := range userinfoRedirects {
			rec := f.do(http.MethodGet, strings.Replace(proxyAuthorizeQuery("upstream-client"), url.QueryEscape(testRedirect), url.QueryEscape(uri), 1), nil)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
				t.Errorf("%s, %s: %d Location=%q", name, uri, rec.Code, rec.Header().Get("Location"))
			}
		}
	}
}

// The page names the host the code goes to on its own line, since a long
// redirect URI can hide it.
func TestConsentPageShowsTheRedirectHost(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	b := newBrowser(f)
	page := b.do(http.MethodGet, b.startTo("upstream-client", "https://app.example:8443/very/long/path/cb?x=1"), nil).Body.String()
	if !strings.Contains(page, `<div class="host">app.example:8443</div>`) {
		t.Errorf("page = %s", page)
	}
}

// authorizeWith is clientID's authorization request with values replaced.
func authorizeWith(clientID string, values url.Values) string {
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {testRedirect},
		"code_challenge":        {challengeOf(testVerifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"client-state"},
	}
	for name, value := range values {
		query[name] = value
	}
	return "/authorize?" + query.Encode()
}

// An authorization request is unauthenticated and its transaction is kept
// for 15 minutes, so the values it stores are capped.
func TestAuthorizeRefusesOversizedStoredValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
	}{
		{"state", strings.Repeat("s", 4097)},
		{"code_challenge", strings.Repeat("c", 129)},
	}
	for _, c := range cases {
		f := consentFixture(t)
		rec := f.do(http.MethodGet, authorizeWith(f.registerClient(), url.Values{c.name: {c.value}}), nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.name) {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}
}

func TestAuthorizeAcceptsAStateOf4KiB(t *testing.T) {
	t.Parallel()
	f := consentFixture(t)
	rec := f.do(http.MethodGet, authorizeWith(f.registerClient(), url.Values{"state": {strings.Repeat("s", 4096)}}), nil)
	if rec.Code != http.StatusFound {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}
