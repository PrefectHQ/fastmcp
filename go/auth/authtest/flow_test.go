package authtest_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

// newIDP starts an IDP that closes when the test ends.
func newIDP(t *testing.T) *authtest.IDP {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	return idp
}

func TestAuthorizeRefusesBadRequests(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	cases := []struct {
		name, key, value string
	}{
		{"no response_type", "response_type", ""},
		{"token response_type", "response_type", "token"},
		{"no client_id", "client_id", ""},
		{"relative redirect_uri", "redirect_uri", "/callback"},
		{"unparsable redirect_uri", "redirect_uri", "http://[::1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			query := authorizeQuery()
			query.Set(c.key, c.value)

			status, _ := authorize(idp, query)

			if status != http.StatusBadRequest {
				t.Fatalf("got %d", status)
			}
		})
	}
}

func TestTokenRefusesBadGrants(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	cases := []struct {
		name     string
		override url.Values
		wantErr  string
	}{
		{"unsupported grant type", url.Values{"grant_type": {"password"}}, "unsupported_grant_type"},
		{"unknown code", url.Values{"code": {"unknown"}}, "invalid_grant"},
		{"wrong verifier", url.Values{"code_verifier": {"another-pkce-verifier-of-forty-three-characters"}}, "invalid_grant"},
		{"no verifier", url.Values{"code_verifier": {""}}, "invalid_grant"},
		{"other redirect_uri", url.Values{"redirect_uri": {"https://app.example/other"}}, "invalid_grant"},
		{"unknown refresh token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"unknown"}}, "invalid_grant"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			form := exchangeForm(codeFor(idp, authorizeQuery()))
			maps.Copy(form, c.override)

			status, body := post(idp.TokenURL(), form)

			if status != http.StatusBadRequest || body["error"] != c.wantErr {
				t.Fatalf("got %d, %v", status, body)
			}
		})
	}
}

func TestCodeWorksOnce(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	form := exchangeForm(codeFor(idp, authorizeQuery()))
	first, _ := post(idp.TokenURL(), form)

	second, body := post(idp.TokenURL(), form)

	if first != http.StatusOK || second != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("got %d, then %d, %v", first, second, body)
	}
}

func TestCodeWithoutChallengeNeedsNoVerifier(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	query := authorizeQuery()
	query.Del("code_challenge")
	form := exchangeForm(codeFor(idp, query))
	form.Del("code_verifier")

	status, body := post(idp.TokenURL(), form)

	if status != http.StatusOK {
		t.Fatalf("got %d, %v", status, body)
	}
}

func TestTokenEndpointRequiresClient(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	idp.RequireClient(clientID, "s3cret")
	cases := []struct {
		name, secret string
		status       int
	}{
		{"right secret", "s3cret", http.StatusOK},
		{"wrong secret", "wrong", http.StatusUnauthorized},
		{"no secret", "", http.StatusUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			form := exchangeForm(codeFor(idp, authorizeQuery()))
			form.Set("client_secret", c.secret)

			status, body := post(idp.TokenURL(), form)

			if status != c.status {
				t.Fatalf("got %d, %v", status, body)
			}
		})
	}
}

func TestTokenResponseMembersPresent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		opts    authtest.TokenOptions
		member  string
		present bool
	}{
		{"refresh token by default", authtest.TokenOptions{}, "refresh_token", true},
		{"no refresh token", authtest.TokenOptions{NoRefresh: true}, "refresh_token", false},
		{"expires_in by default", authtest.TokenOptions{}, "expires_in", true},
		{"no expires_in", authtest.TokenOptions{OmitExpiresIn: true}, "expires_in", false},
		{"ID token", authtest.TokenOptions{}, "id_token", true},
		{"extra member", authtest.TokenOptions{Extra: map[string]any{"foo": 1}}, "foo", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			idp.SetTokenOptions(c.opts)

			_, present := signIn(idp)[c.member]

			if present != c.present {
				t.Fatalf("%s present: got %v", c.member, present)
			}
		})
	}
}

func TestTokenResponseMemberValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		opts   authtest.TokenOptions
		member string
		want   string
	}{
		{"default lifetime", authtest.TokenOptions{}, "expires_in", "3600"},
		{"lifetime", authtest.TokenOptions{ExpiresIn: 60}, "expires_in", "60"},
		{"requested scope", authtest.TokenOptions{}, "scope", "notes:read"},
		{"granted scope", authtest.TokenOptions{Scope: "admin"}, "scope", "admin"},
		{"token type", authtest.TokenOptions{}, "token_type", "Bearer"},
		{"extra replaces a member", authtest.TokenOptions{Extra: map[string]any{"token_type": "bearer"}}, "token_type", "bearer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			idp.SetTokenOptions(c.opts)

			got := fmt.Sprint(signIn(idp)[c.member])

			if got != c.want {
				t.Fatalf("%s: got %q, want %q", c.member, got, c.want)
			}
		})
	}
}

// claims returns the claims of a JWT without verifying it. The examples
// show that the tokens verify against the IDP's keys.
func claims(t *testing.T, token string) jwt.MapClaims {
	t.Helper()
	got := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTokenClaims(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		opts         authtest.TokenOptions
		token, claim string
		want         string
	}{
		{"default subject", authtest.TokenOptions{}, "access_token", "sub", "alice"},
		{"subject", authtest.TokenOptions{Subject: "bob"}, "access_token", "sub", "bob"},
		{"ID token subject", authtest.TokenOptions{Subject: "bob"}, "id_token", "sub", "bob"},
		{"client", authtest.TokenOptions{}, "access_token", "client_id", clientID},
		{"no audience", authtest.TokenOptions{}, "access_token", "aud", "<nil>"},
		{"audience", authtest.TokenOptions{Audience: "https://mcp.example"}, "access_token", "aud", "https://mcp.example"},
		{"ID token audience", authtest.TokenOptions{Audience: "https://mcp.example"}, "id_token", "aud", clientID},
		{"scope", authtest.TokenOptions{Scope: "admin"}, "access_token", "scope", "admin"},
		{"claim", authtest.TokenOptions{Claims: map[string]any{"tenant": "acme"}}, "access_token", "tenant", "acme"},
		{"ID token claim", authtest.TokenOptions{Claims: map[string]any{"tenant": "acme"}}, "id_token", "tenant", "acme"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			idp.SetTokenOptions(c.opts)

			got := fmt.Sprint(claims(t, fmt.Sprint(signIn(idp)[c.token]))[c.claim])

			if got != c.want {
				t.Fatalf("%s %s: got %q, want %q", c.token, c.claim, got, c.want)
			}
		})
	}
}

func TestRefreshKeepsTheGrant(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {fmt.Sprint(signIn(idp)["refresh_token"])}}

	status, body := post(idp.TokenURL(), refresh)

	if status != http.StatusOK || body["scope"] != "notes:read" || claims(t, fmt.Sprint(body["id_token"]))["aud"] != clientID {
		t.Fatalf("got %d, %v", status, body)
	}
}

func TestDiscoveryDocument(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	cases := []struct {
		url, member, want string
	}{
		{idp.ConfigurationURL(), "issuer", idp.URL},
		{idp.ConfigurationURL(), "authorization_endpoint", idp.AuthorizeURL()},
		{idp.ConfigurationURL(), "token_endpoint", idp.TokenURL()},
		{idp.ConfigurationURL(), "revocation_endpoint", idp.RevocationURL()},
		{idp.ConfigurationURL(), "jwks_uri", idp.JWKSURI()},
		{idp.ConfigurationURL(), "introspection_endpoint", idp.IntrospectionURL()},
		{idp.ConfigurationURL(), "response_types_supported", "[code]"},
		{idp.ConfigurationURL(), "subject_types_supported", "[public]"},
		{idp.ConfigurationURL(), "id_token_signing_alg_values_supported", "[RS256]"},
		{idp.ConfigurationURL(), "code_challenge_methods_supported", "[S256]"},
		{idp.MetadataURL(), "issuer", idp.URL},
		{idp.MetadataURL(), "authorization_endpoint", idp.AuthorizeURL()},
		{idp.MetadataURL(), "token_endpoint", idp.TokenURL()},
	}
	for _, c := range cases {
		t.Run(c.url[len(idp.URL):]+" "+c.member, func(t *testing.T) {
			t.Parallel()

			status, doc := get(c.url)

			if got := fmt.Sprint(doc[c.member]); status != http.StatusOK || got != c.want {
				t.Fatalf("got %d, %q, want %q", status, got, c.want)
			}
		})
	}
}

func TestErrorBodyAnswersEveryEndpoint(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	idp.SetFault(authtest.ErrorBody)
	cases := []string{idp.JWKSURI(), idp.MetadataURL(), idp.ConfigurationURL(), idp.IntrospectionURL(), idp.TokenURL()}
	for _, target := range cases {
		t.Run(target[len(idp.URL):], func(t *testing.T) {
			t.Parallel()

			status, body := post(target, url.Values{"token": {"t-1"}})

			if status != http.StatusOK || body["error"] != "server_error" {
				t.Fatalf("got %d, %v", status, body)
			}
		})
	}
}
