package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/store"
)

// cimdProvider serves a provider at https://server.example.com whose CIMD
// manager reads documents from host. Its backend stores client-1, which
// has a secret, and a client under the document's URL, to show that the
// provider resolves that URL from the document instead.
func cimdProvider(t *testing.T, host *docHost) http.Handler {
	t.Helper()
	backend := NewStoreBackend(store.NewMemory(), StoreBackendOptions{})
	for _, c := range []*Client{
		{ClientID: testDocURL, RedirectURIs: []string{"https://attacker.example/cb"}, TokenEndpointAuthMethod: "none"},
		{ClientID: "client-1", ClientSecret: "s3cret", RedirectURIs: []string{"http://localhost:3000/callback"}},
	} {
		if err := backend.RegisterClient(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	p, err := NewProvider(backend, Options{BaseURL: "https://server.example.com", CIMD: managerFor(host, CIMDOptions{AllowedRedirectPatterns: DefaultLocalhostPatterns})})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, r := range p.Routes("/mcp") {
		mux.Handle(r.Path, r.Handler)
	}
	return mux
}

func serveCIMD(t *testing.T, h http.Handler, method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "https://server.example.com"+target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProviderResolvesADocumentURLThroughTheCIMDManager(t *testing.T) {
	t.Parallel()
	host := newDocHost(t, respond(withMember(documentFor(testDocURL), `"token_endpoint_auth_method": "none"`)))
	h := cimdProvider(t, host)
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {testDocURL},
		"redirect_uri":          {"http://localhost:53817/callback"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	rec := serveCIMD(t, h, http.MethodGet, "/authorize?"+query.Encode(), nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || location.Host != "localhost:53817" || location.Query().Get("code") == "" {
		t.Fatalf("authorize = %d %q %q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	token := serveCIMD(t, h, http.MethodPost, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {testDocURL},
		"code":          {location.Query().Get("code")},
		"redirect_uri":  {"http://localhost:53817/callback"},
		"code_verifier": {verifier},
	})
	if token.Code != http.StatusOK {
		t.Errorf("token = %d %q", token.Code, token.Body.String())
	}
}

func TestProviderRefusesARedirectTheDocumentDoesNotList(t *testing.T) {
	t.Parallel()
	host := newDocHost(t, respond(documentFor(testDocURL)))
	h := cimdProvider(t, host)
	query := url.Values{"response_type": {"code"}, "client_id": {testDocURL}, "redirect_uri": {"https://attacker.example/cb"}, "code_challenge": {"c"}}
	rec := serveCIMD(t, h, http.MethodGet, "/authorize?"+query.Encode(), nil)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
		t.Errorf("authorize = %d %q %q", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
}

const assertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"

// inlineJWKS returns the IDP's key set as JSON, for a document to carry.
func inlineJWKS(t *testing.T, idp *authtest.IDP) string {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, idp.JWKSURI(), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return string(data)
}

// unsignedJWT builds a token from a header and payload as written.
func unsignedJWT(header, payload string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(header)) + "." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".c2ln"
}

func TestPrivateKeyJWTClientAuthentication(t *testing.T) {
	t.Parallel()
	idp, other := authtest.New(), authtest.New()
	t.Cleanup(idp.Close)
	t.Cleanup(other.Close)
	clock := newTestClock()
	doc := withMember(documentFor(testDocURL), `"grant_types": ["authorization_code", "refresh_token"], "token_endpoint_auth_method": "private_key_jwt", "jwks": `+inlineJWKS(t, idp))
	cases := []struct {
		name string
		form url.Values
		code string
		want string
	}{
		{"no assertion", url.Values{"client_assertion_type": {assertionType}}, "invalid_client", "Missing client_assertion"},
		{"not a JWT", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {"abc"}}, "invalid_client", "Invalid client assertion"},
		{"header not an object", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {unsignedJWT(`[]`, `{}`)}}, "invalid_client", "Invalid client assertion"},
		{"payload not JSON", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {unsignedJWT(`{}`, `{`)}}, "invalid_client", "Invalid client assertion"},
		{"no subject", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {unsignedJWT(`{}`, `{"iss": "x"}`)}}, "invalid_client", "Missing client assertion subject"},
		{"unknown subject", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {unsignedJWT(`{}`, `{"sub": "nobody"}`)}}, "invalid_client", "Invalid client_id"},
		{"subject is a secret client", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {unsignedJWT(`{}`, `{"sub": "client-1"}`)}}, "invalid_client", "Client does not use private_key_jwt"},
		{"wrong assertion type", url.Values{"client_id": {testDocURL}, "client_assertion_type": {"x"}}, "invalid_client", "Invalid client_assertion_type: expected " + assertionType},
		{"named client without assertion", url.Values{"client_id": {testDocURL}, "client_assertion_type": {assertionType}}, "invalid_client", "Missing client_assertion"},
		{"another key", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {idpAssertion(other, clock, "j-other")}}, "invalid_client", "Invalid client assertion: "},
		{"valid assertion", url.Values{"client_assertion_type": {assertionType}, "client_assertion": {idpAssertion(idp, clock, "j-valid")}}, "invalid_grant", "refresh token does not exist"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := cimdProvider(t, newDocHost(t, respond(doc)))
			form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}}
			for k, v := range c.form {
				form[k] = v
			}
			rec := serveCIMD(t, h, http.MethodPost, "/token", form)
			var body struct {
				Error       string `json:"error"`
				Description string `json:"error_description"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if body.Error != c.code || !strings.HasPrefix(body.Description, c.want) {
				t.Errorf("%d %q, want %s %q", rec.Code, rec.Body.String(), c.code, c.want)
			}
		})
	}
}

// authorizeScope runs an authorization request for testDocURL asking for
// scope, and returns the code redirect's error, or "code" when it got one.
func authorizeScope(t *testing.T, p *Provider, scope string) string {
	t.Helper()
	query := url.Values{"response_type": {"code"}, "client_id": {testDocURL}, "redirect_uri": {"http://localhost:5555/callback"}, "code_challenge": {"c"}, "scope": {scope}}
	rec := serveCIMD(t, routesOf(t, p), http.MethodGet, "/authorize?"+query.Encode(), nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	if location.Query().Get("code") != "" {
		return "code"
	}
	return location.Query().Get("error") + rec.Body.String()
}

// Python FastMCP gives its CIMD manager the server's valid scopes, or its
// required scopes when it has none, so a document cannot widen them.
func TestDocumentScopesFallBackToTheRequiredScopes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		document string
		opts     Options
		cimd     CIMDOptions
		scope    string
		want     string
	}{
		{"a required scope", `"scope": "read admin"`, Options{RequiredScopes: []string{"read"}}, CIMDOptions{}, "read", "code"},
		{"a scope outside the required scopes", `"scope": "read admin"`, Options{RequiredScopes: []string{"read"}}, CIMDOptions{}, "admin", "invalid_scope"},
		{"no valid or required scopes", `"scope": "read admin"`, Options{}, CIMDOptions{}, "read", "invalid_scope"},
		{"the manager's valid scopes", `"scope": "read admin"`, Options{}, CIMDOptions{ValidScopes: []string{"read", "admin"}}, "admin", "code"},
		{"the registration's valid scopes", `"scope": "read admin"`, Options{RequiredScopes: []string{"admin"}, ClientRegistration: ClientRegistrationOptions{ValidScopes: []string{"read"}}}, CIMDOptions{}, "admin", "invalid_scope"},
		{"the server's default scope", `"software_id": "x"`, Options{}, CIMDOptions{DefaultScope: "read"}, "read", "code"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, respond(withMember(documentFor(testDocURL), c.document)))
			opts := c.opts
			opts.BaseURL, opts.CIMD = "https://server.example.com", managerFor(host, c.cimd)
			p, err := NewProvider(NewStoreBackend(store.NewMemory(), StoreBackendOptions{}), opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := authorizeScope(t, p, c.scope); got != c.want {
				t.Errorf("authorize for %q = %q, want %q", c.scope, got, c.want)
			}
		})
	}
}
