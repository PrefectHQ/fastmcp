package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func TestAuthorizeAnswersBackendErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		err      error
		location string
	}{
		{"authorize error", &oauth.AuthorizeError{Code: "access_denied", Description: "no"}, testRedirect + "?error=access_denied&error_description=no&state=st&iss=http%3A%2F%2Flocalhost%3A8000%2F"},
		{"other error", errBackend, testRedirect + "?error=server_error&error_description=An+unexpected+error+occurred&state=st&iss=http%3A%2F%2Flocalhost%3A8000%2F"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			registeredClient(t, backend)
			backend.authorize = func(context.Context, *oauth.Client, oauth.AuthorizationParams) (string, error) { return "", c.err }
			s := newTestServer(t, backend, oauth.Options{})
			rec := s.do(http.MethodGet, authorizeQuery(), nil)
			if got := rec.Header().Get("Location"); rec.Code != http.StatusFound || got != c.location {
				t.Errorf("%d %q, want a redirect to %q", rec.Code, got, c.location)
			}
		})
	}
}

func TestAuthorizeFailsWhenTheBackendCannotLoadClients(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		query string
	}{
		{"valid request", authorizeQuery()},
		{"invalid request", "/authorize?client_id=client-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			backend.getClient = func(context.Context, string) (*oauth.Client, error) { return nil, errBackend }
			s := newTestServer(t, backend, oauth.Options{})
			if rec := s.do(http.MethodGet, c.query, nil); rec.Code != http.StatusInternalServerError {
				t.Errorf("%d, want 500", rec.Code)
			}
		})
	}
}

func TestIssuerIsAddedOnlyToClientRedirects(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	backend.authorize = func(context.Context, *oauth.Client, oauth.AuthorizationParams) (string, error) {
		return "https://login.example/?next=1", nil
	}
	s := newTestServer(t, backend, oauth.Options{})
	rec := s.do(http.MethodGet, authorizeQuery(), nil)
	if got := rec.Header().Get("Location"); got != "https://login.example/?next=1" {
		t.Errorf("Location = %q", got)
	}
}

func TestUnknownClientHelpReadsAPostedForm(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, newScriptedBackend(), oauth.Options{UnknownClientHelp: true})
	form := url.Values{"response_type": {"code"}, "client_id": {"nobody"}, "code_challenge": {"c"}}
	rec := s.do(http.MethodPost, "/authorize", form)
	if got := rec.Header().Get("Link"); !strings.Contains(got, "/register") {
		t.Errorf("Link = %q", got)
	}
}

func TestRegisterRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want string
	}{
		{"truncated string", `{"a": "b`, `: Invalid JSON: EOF while parsing a string at line 1 column 8`},
		{"truncated list", `{"a": [1, `, `: Invalid JSON: EOF while parsing a value at line 1 column 10`},
		{"truncated nested list", `[[1]`, `: Invalid JSON: EOF while parsing a list at line 1 column 4`},
		{"escaped quote", `{"a": "\"`, `: Invalid JSON: EOF while parsing a string at line 1 column 9`},
		{"second line", "{\n", `: Invalid JSON: EOF while parsing an object at line 2 column 0`},
		{"bad token", `{"a": nope}`, `: Invalid JSON: invalid character 'o' in literal null (expecting 'u')`},
		{"trailing data", `{} {}`, `: Invalid JSON: trailing characters`},
		{"non-string list item", `{"redirect_uris": ["http://localhost/cb"], "contacts": [1]}`, "contacts.0: Input should be a valid string"},
		{"not a list", `{"redirect_uris": "http://localhost/cb"}`, "redirect_uris: Input should be a valid array"},
		{"non-string auth method", `{"redirect_uris": ["http://localhost/cb"], "token_endpoint_auth_method": 1}`, "token_endpoint_auth_method: Input should be 'none', 'client_secret_post', 'client_secret_basic' or 'private_key_jwt'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t, newScriptedBackend(), oauth.Options{ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true}})
			rec := s.do(http.MethodPost, "/register", c.body)
			if code, d := errorOf(t, rec); code != "invalid_client_metadata" || d != c.want {
				t.Errorf("%s %q, want %q", code, d, c.want)
			}
		})
	}
}

func TestRegisterStoresWhatItReturns(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	s := newTestServer(t, backend, oauth.Options{ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true, ClientSecretExpiry: time.Hour}})
	body := `{"redirect_uris": ["http://localhost:3000"], "jwks": {"keys": []}, "logo_uri": "https://EXAMPLE.com", "software_id": "s", "software_version": "1"}`
	rec := s.do(http.MethodPost, "/register", body)
	var got oauth.Client
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	stored, _ := backend.GetClient(context.Background(), got.ClientID)
	secretHash := sha256.Sum256([]byte(got.ClientSecret))
	if *got.ClientSecretExpiresAt != *got.ClientIDIssuedAt+3600 || stored.ClientSecretSHA256 != hex.EncodeToString(secretHash[:]) || got.LogoURI != "https://example.com" || got.JWKS != nil {
		t.Errorf("registered %+v, stored %+v", got, stored)
	}
}

func TestRegisterAnswersBackendErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"registration error", &oauth.RegistrationError{Code: "invalid_redirect_uri", Description: "no"}, 400, `{"error":"invalid_redirect_uri","error_description":"no"}`},
		{"other error", errBackend, 500, "Internal Server Error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			backend.registerClient = func(context.Context, *oauth.Client) error { return c.err }
			s := newTestServer(t, backend, oauth.Options{ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true}})
			rec := s.do(http.MethodPost, "/register", `{"redirect_uris": ["http://localhost/cb"]}`)
			if rec.Code != c.status || rec.Body.String() != c.body {
				t.Errorf("%d %q", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestClientAuthentication(t *testing.T) {
	t.Parallel()
	expired := time.Now().Add(-time.Hour).Unix()
	cases := []struct {
		name    string
		client  func(*oauth.Client)
		form    url.Values
		headers []string
		code    string
		want    string
	}{
		{"secret expired", func(c *oauth.Client) {
			c.TokenEndpointAuthMethod, c.ClientSecret, c.ClientSecretExpiresAt = "client_secret_post", "s", &expired
		}, url.Values{"client_secret": {"s"}}, nil, "invalid_client", "Client secret has expired"},
		{
			"no stored secret", func(c *oauth.Client) { c.TokenEndpointAuthMethod = "client_secret_post" }, nil, nil, "invalid_client",
			"Client is registered for secret-based authentication but has no stored secret",
		},
		{"unknown method", func(c *oauth.Client) { c.TokenEndpointAuthMethod = "tls_client_auth" }, nil, nil, "invalid_client", "Unsupported auth method: tls_client_auth"},
		{"no method", func(c *oauth.Client) { c.TokenEndpointAuthMethod = "" }, nil, nil, "invalid_client", "Unsupported auth method: None"},
		{"private_key_jwt without CIMD", func(c *oauth.Client) { c.TokenEndpointAuthMethod = "private_key_jwt" }, nil, nil, "invalid_client", "Unsupported auth method: private_key_jwt"},
		{
			"basic not UTF-8", func(c *oauth.Client) { c.TokenEndpointAuthMethod, c.ClientSecret = "client_secret_basic", "s" }, nil,
			[]string{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte{0xff, ':'})},
			"invalid_client", "Invalid Basic authentication header",
		},
		{
			"basic with escapes and noise", func(c *oauth.Client) { c.TokenEndpointAuthMethod, c.ClientSecret = "client_secret_basic", "s:/" }, nil,
			[]string{"Authorization", "Basic *" + base64.StdEncoding.EncodeToString([]byte("client-1:s%3A%2F"))},
			"invalid_grant", "refresh token does not exist",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			registeredClient(t, backend, c.client)
			s := newTestServer(t, backend, oauth.Options{})
			form := url.Values{"client_id": {"client-1"}, "grant_type": {"refresh_token"}, "refresh_token": {"r"}}
			for k, v := range c.form {
				form[k] = v
			}
			rec := s.do(http.MethodPost, "/token", form, c.headers...)
			if code, d := errorOf(t, rec); code != c.code || d != c.want {
				t.Errorf("%s %q, want %s %q", code, d, c.code, c.want)
			}
		})
	}
}

func TestRefreshRotationIsSingleUse(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	client := registeredClient(t, backend)
	s := newTestServer(t, backend, oauth.Options{})
	rec := s.do(http.MethodPost, "/token", codeExchange(s.issueCode()))
	var tokens struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokens)
	refresh, _ := backend.LoadRefreshToken(context.Background(), client, tokens.RefreshToken)
	if _, err := backend.ExchangeRefreshToken(context.Background(), client, refresh, []string{"admin"}); !isTokenError(err, "invalid_scope") {
		t.Errorf("wider scope = %v", err)
	}
	if _, err := backend.ExchangeRefreshToken(context.Background(), client, refresh, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.ExchangeRefreshToken(context.Background(), client, refresh, nil); !isTokenError(err, "invalid_grant") {
		t.Errorf("second rotation = %v", err)
	}
}

func isTokenError(err error, code string) bool {
	var tokenErr *oauth.TokenError
	return errors.As(err, &tokenErr) && tokenErr.Code == code
}

func TestStoreBackendExpiry(t *testing.T) {
	t.Parallel()
	now := time.Now()
	clock := func() time.Time { return now }
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{RefreshTokenLifetime: time.Hour, Now: func() time.Time { return clock() }})
	client := registeredClient(t, backend)
	location, _ := backend.Authorize(context.Background(), client, oauth.AuthorizationParams{RedirectURI: testRedirect, Scopes: []string{"read", "admin"}})
	u, _ := url.Parse(location)
	code, _ := backend.LoadAuthorizationCode(context.Background(), client, u.Query().Get("code"))
	tokens, err := backend.ExchangeAuthorizationCode(context.Background(), client, code)
	if err != nil || strings.Join(tokens.Scopes, " ") != "read" {
		t.Fatalf("tokens %+v, %v", tokens, err)
	}
	other := exampleTokens(backend, client)
	later := now.Add(2 * time.Hour)
	clock = func() time.Time { return later }
	refresh, err2 := backend.LoadRefreshToken(context.Background(), client, tokens.RefreshToken)
	access, err1 := backend.LoadAccessToken(context.Background(), other.AccessToken)
	if access != nil || refresh != nil || err1 != nil || err2 != nil {
		t.Errorf("after expiry: %v %v %v %v", access, refresh, err1, err2)
	}
}

func TestStoreBackendRefusesAnUnregisteredClient(t *testing.T) {
	t.Parallel()
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})
	_, err := backend.Authorize(context.Background(), &oauth.Client{ClientID: "ghost"}, oauth.AuthorizationParams{RedirectURI: testRedirect})
	var authErr *oauth.AuthorizeError
	if !errors.As(err, &authErr) || authErr.Code != "unauthorized_client" {
		t.Errorf("Authorize = %v", err)
	}
}

func TestRevokeByHint(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	s := newTestServer(t, backend, oauth.Options{Revocation: true})
	rec := s.do(http.MethodPost, "/token", codeExchange(s.issueCode()))
	var tokens struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokens)
	revoke := url.Values{"client_id": {"client-1"}, "client_secret": {""}, "token": {tokens.AccessToken}, "token_type_hint": {"refresh_token"}}
	if rec := s.do(http.MethodPost, "/revoke", revoke); rec.Code != http.StatusOK {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if _, err := s.provider.VerifyToken(context.Background(), tokens.AccessToken); !errors.Is(err, fastmcp.ErrInvalidToken) {
		t.Errorf("token after revocation: %v", err)
	}
}

func TestRevokeAnswersBackendErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script func(*scriptedBackend)
	}{
		{"get client", func(b *scriptedBackend) {
			b.getClient = func(context.Context, string) (*oauth.Client, error) { return nil, errBackend }
		}},
		{"load access token", func(b *scriptedBackend) {
			b.loadAccess = func(context.Context, string) (*fastmcp.VerifiedToken, error) { return nil, errBackend }
		}},
		{"load refresh token", func(b *scriptedBackend) {
			b.loadRefresh = func(context.Context, *oauth.Client, string) (*oauth.RefreshToken, error) { return nil, errBackend }
		}},
		{"revoke", func(b *scriptedBackend) {
			b.loadAccess = func(context.Context, string) (*fastmcp.VerifiedToken, error) {
				return &fastmcp.VerifiedToken{ClientID: "client-1"}, nil
			}
			b.revokeAccess = func(context.Context, *fastmcp.VerifiedToken) error { return errBackend }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			registeredClient(t, backend)
			c.script(backend)
			s := newTestServer(t, backend, oauth.Options{Revocation: true})
			rec := s.do(http.MethodPost, "/revoke", url.Values{"client_id": {"client-1"}, "client_secret": {""}, "token": {"t"}})
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("%d %q, want 500", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRevokeLeavesAnotherClientsAccessToken(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	revoked := false
	backend.loadAccess = func(context.Context, string) (*fastmcp.VerifiedToken, error) {
		return &fastmcp.VerifiedToken{ClientID: "client-2"}, nil
	}
	backend.revokeAccess = func(context.Context, *fastmcp.VerifiedToken) error { revoked = true; return nil }
	s := newTestServer(t, backend, oauth.Options{Revocation: true})
	rec := s.do(http.MethodPost, "/revoke", url.Values{"client_id": {"client-1"}, "client_secret": {""}, "token": {"t"}})
	if rec.Code != http.StatusOK || revoked {
		t.Errorf("%d, revoked %v", rec.Code, revoked)
	}
}

func TestIdentityAssertionGrant(t *testing.T) {
	t.Parallel()
	jwtClient := func(c *oauth.Client) {
		c.GrantTypes = []string{oauth.GrantAuthorizationCode, oauth.GrantJWTBearer}
		c.TokenEndpointAuthMethod, c.ClientSecret = "client_secret_post", "s3cret"
	}
	cases := []struct {
		name     string
		client   func(*oauth.Client)
		form     url.Values
		exchange func(context.Context, *oauth.Client, oauth.IdentityAssertionParams) (*oauth.Token, error)
		status   int
		body     string
	}{
		{
			"not registered for it", func(*oauth.Client) {},
			url.Values{"assertion": {"a"}},
			nil, 400,
			`{"error":"unsupported_grant_type","error_description":"Unsupported grant type (supported grant types are ['authorization_code', 'refresh_token'])"}`,
		},
		{"no assertion", jwtClient, nil, nil, 400, `{"error":"invalid_request","error_description":"Missing assertion"}`},
		{
			"base backend", jwtClient,
			url.Values{"assertion": {"a"}},
			nil, 400,
			`{"error":"unsupported_grant_type","error_description":"The JWT bearer grant is not supported by this authorization server"}`,
		},
		{"invalid assertion", jwtClient, url.Values{"assertion": {"a"}}, func(context.Context, *oauth.Client, oauth.IdentityAssertionParams) (*oauth.Token, error) {
			return nil, &oauth.TokenError{Code: "invalid_grant", Description: "expired"}
		}, 401, `{"error":"invalid_grant","error_description":"expired"}`},
		{"granted", jwtClient, url.Values{"assertion": {"a"}, "scope": {"read write"}, "resource": {"http://localhost:8000/mcp"}}, func(_ context.Context, _ *oauth.Client, p oauth.IdentityAssertionParams) (*oauth.Token, error) {
			return &oauth.Token{AccessToken: p.Assertion + "|" + strings.Join(p.Scopes, ",") + "|" + p.Resource}, nil
		}, 200, `{"access_token":"a|read,write|http://localhost:8000/mcp","token_type":"Bearer"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			registeredClient(t, backend, c.client)
			backend.identityExchange = c.exchange
			s := newTestServer(t, backend, oauth.Options{IdentityAssertion: true})
			form := url.Values{"grant_type": {oauth.GrantJWTBearer}, "client_id": {"client-1"}, "client_secret": {"s3cret"}}
			for k, v := range c.form {
				form[k] = v
			}
			rec := s.do(http.MethodPost, "/token", form)
			if rec.Code != c.status || rec.Body.String() != c.body {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body.String(), c.status, c.body)
			}
		})
	}
}

func TestJWTBearerGrantWhenNotEnabled(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend, func(c *oauth.Client) { c.GrantTypes = []string{oauth.GrantJWTBearer} })
	s := newTestServer(t, backend, oauth.Options{})
	rec := s.do(http.MethodPost, "/token", url.Values{"grant_type": {oauth.GrantJWTBearer}, "client_id": {"client-1"}, "assertion": {"a"}})
	if _, d := errorOf(t, rec); d != "The JWT bearer grant is not supported by this authorization server" {
		t.Errorf("%q", d)
	}
}

func TestTokenRefusesAnInvalidRedirectURI(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	s := newTestServer(t, backend, oauth.Options{})
	form := codeExchange("c")
	form.Set("redirect_uri", "not a url")
	rec := s.do(http.MethodPost, "/token", form)
	if _, d := errorOf(t, rec); d != "authorization_code.redirect_uri: Input should be a valid URL, relative URL without a base" {
		t.Errorf("%q", d)
	}
}
