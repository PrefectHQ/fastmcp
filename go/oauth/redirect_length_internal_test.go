package oauth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A document's redirect_uris are patterns the client writes, and anyone can
// send a redirect URI of up to the body limit, so these tests pin the caps
// that keep matching one against the other cheap.

// longURI returns uri padded with a query to n bytes.
func longURI(uri string, n int) string {
	return uri + "?x=" + strings.Repeat("a", n-len(uri)-3)
}

func TestMatchesAllowedPatternRefusesOverlongInput(t *testing.T) {
	t.Parallel()
	wide := "https://app.example.com/*"
	cases := []struct {
		name         string
		uri, pattern string
		want         bool
	}{
		{"a URI at the cap", longURI("https://app.example.com/cb", maxRedirectURILength), wide, true},
		{"a URI over the cap", longURI("https://app.example.com/cb", maxRedirectURILength+1), wide, false},
		{"a pattern at the cap", "https://app.example.com/cb", wide + strings.Repeat("*", maxRedirectURILength-len(wide)), true},
		{"a pattern over the cap", "https://app.example.com/cb", wide + strings.Repeat("*", maxRedirectURILength+1-len(wide)), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := MatchesAllowedPattern(c.uri, c.pattern); got != c.want {
				t.Errorf("MatchesAllowedPattern = %v, want %v", got, c.want)
			}
		})
	}
}

func TestEndpointsRefuseAnOverlongRedirectURI(t *testing.T) {
	t.Parallel()
	redirect := longURI("http://localhost:5555/callback", maxRedirectURILength+1)
	cases := []struct {
		name, method, target string
		form                 url.Values
		want                 string
	}{
		{"authorize", http.MethodGet, "/authorize?" + url.Values{
			"response_type": {"code"}, "client_id": {testDocURL}, "redirect_uri": {redirect}, "code_challenge": {"c"},
		}.Encode(), nil, "redirect_uri: URL should have at most 2048 bytes"},
		{"token", http.MethodPost, "/token", url.Values{
			"grant_type": {"authorization_code"}, "client_id": {testDocURL}, "code": {"c"}, "redirect_uri": {redirect}, "code_verifier": {"v"},
		}, "authorization_code.redirect_uri: URL should have at most 2048 bytes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, respond(withMember(documentFor(testDocURL), `"token_endpoint_auth_method": "none"`)))
			rec := serveCIMD(t, cimdProvider(t, host), c.method, c.target, c.form)
			var body struct {
				Error       string `json:"error"`
				Description string `json:"error_description"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" || body.Error != "invalid_request" || body.Description != c.want {
				t.Errorf("%s = %d %q %q", c.name, rec.Code, rec.Header().Get("Location"), rec.Body.String())
			}
		})
	}
}
