package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// errBackend is the error a scripted backend fails with.
var errBackend = errors.New("backend unavailable")

// scriptedBackend is a StoreBackend whose methods a test can replace one
// by one, to reach answers the in-memory backend never gives.
type scriptedBackend struct {
	*oauth.StoreBackend
	getClient        func(ctx context.Context, clientID string) (*oauth.Client, error)
	registerClient   func(ctx context.Context, client *oauth.Client) error
	authorize        func(ctx context.Context, client *oauth.Client, params oauth.AuthorizationParams) (string, error)
	loadCode         func(ctx context.Context, client *oauth.Client, code string) (*oauth.AuthorizationCode, error)
	exchangeCode     func(ctx context.Context, client *oauth.Client, code *oauth.AuthorizationCode) (*oauth.Token, error)
	loadRefresh      func(ctx context.Context, client *oauth.Client, token string) (*oauth.RefreshToken, error)
	loadAccess       func(ctx context.Context, token string) (*fastmcp.VerifiedToken, error)
	revokeAccess     func(ctx context.Context, token *fastmcp.VerifiedToken) error
	revokeRefresh    func(ctx context.Context, token *oauth.RefreshToken) error
	identityExchange func(ctx context.Context, client *oauth.Client, params oauth.IdentityAssertionParams) (*oauth.Token, error)
}

func newScriptedBackend() *scriptedBackend {
	return &scriptedBackend{StoreBackend: oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})}
}

func (b *scriptedBackend) GetClient(ctx context.Context, clientID string) (*oauth.Client, error) {
	if b.getClient != nil {
		return b.getClient(ctx, clientID)
	}
	return b.StoreBackend.GetClient(ctx, clientID)
}

func (b *scriptedBackend) RegisterClient(ctx context.Context, client *oauth.Client) error {
	if b.registerClient != nil {
		return b.registerClient(ctx, client)
	}
	return b.StoreBackend.RegisterClient(ctx, client)
}

func (b *scriptedBackend) Authorize(ctx context.Context, client *oauth.Client, params oauth.AuthorizationParams) (string, error) {
	if b.authorize != nil {
		return b.authorize(ctx, client, params)
	}
	return b.StoreBackend.Authorize(ctx, client, params)
}

func (b *scriptedBackend) LoadAuthorizationCode(ctx context.Context, client *oauth.Client, code string) (*oauth.AuthorizationCode, error) {
	if b.loadCode != nil {
		return b.loadCode(ctx, client, code)
	}
	return b.StoreBackend.LoadAuthorizationCode(ctx, client, code)
}

func (b *scriptedBackend) ExchangeAuthorizationCode(ctx context.Context, client *oauth.Client, code *oauth.AuthorizationCode) (*oauth.Token, error) {
	if b.exchangeCode != nil {
		return b.exchangeCode(ctx, client, code)
	}
	return b.StoreBackend.ExchangeAuthorizationCode(ctx, client, code)
}

func (b *scriptedBackend) LoadRefreshToken(ctx context.Context, client *oauth.Client, token string) (*oauth.RefreshToken, error) {
	if b.loadRefresh != nil {
		return b.loadRefresh(ctx, client, token)
	}
	return b.StoreBackend.LoadRefreshToken(ctx, client, token)
}

func (b *scriptedBackend) LoadAccessToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if b.loadAccess != nil {
		return b.loadAccess(ctx, token)
	}
	return b.StoreBackend.LoadAccessToken(ctx, token)
}

func (b *scriptedBackend) RevokeAccessToken(ctx context.Context, token *fastmcp.VerifiedToken) error {
	if b.revokeAccess != nil {
		return b.revokeAccess(ctx, token)
	}
	return b.StoreBackend.RevokeAccessToken(ctx, token)
}

func (b *scriptedBackend) RevokeRefreshToken(ctx context.Context, token *oauth.RefreshToken) error {
	if b.revokeRefresh != nil {
		return b.revokeRefresh(ctx, token)
	}
	return b.StoreBackend.RevokeRefreshToken(ctx, token)
}

func (b *scriptedBackend) ExchangeIdentityAssertion(ctx context.Context, client *oauth.Client, params oauth.IdentityAssertionParams) (*oauth.Token, error) {
	if b.identityExchange != nil {
		return b.identityExchange(ctx, client, params)
	}
	return b.StoreBackend.ExchangeIdentityAssertion(ctx, client, params)
}

// testServer serves a provider's routes for an MCP endpoint at /mcp.
type testServer struct {
	t        *testing.T
	provider *oauth.Provider
	handler  http.Handler
}

func newTestServer(t *testing.T, backend oauth.Backend, opts oauth.Options) *testServer {
	t.Helper()
	if opts.BaseURL == "" {
		opts.BaseURL = "http://localhost:8000"
	}
	provider, err := oauth.NewProvider(backend, opts)
	if err != nil {
		t.Fatal(err)
	}
	routes := append(provider.Routes("/mcp"), provider.WellKnownRoutes("/mcp")...)
	return &testServer{t: t, provider: provider, handler: serveRoutes(routes)}
}

// do sends a request. A body of url.Values is sent as a form.
func (s *testServer) do(method, target string, body any, headers ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	var reader io.Reader = strings.NewReader("")
	contentType := ""
	switch b := body.(type) {
	case url.Values:
		reader, contentType = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	case string:
		reader, contentType = strings.NewReader(b), "application/json"
	case io.Reader:
		reader = b
	}
	req := httptest.NewRequestWithContext(s.t.Context(), method, "http://localhost:8000"+target, reader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

// errorOf decodes an OAuth error response.
func errorOf(t *testing.T, rec *httptest.ResponseRecorder) (code, description string) {
	t.Helper()
	var body struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("not an OAuth error: %d %q", rec.Code, rec.Body.String())
	}
	return body.Error, body.Description
}

const (
	testVerifier = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testRedirect = "http://localhost:3000/callback"
)

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// registeredClient is a public client in a backend, registered directly.
func registeredClient(t *testing.T, backend oauth.Backend, mutate ...func(*oauth.Client)) *oauth.Client {
	t.Helper()
	client := &oauth.Client{ClientID: "client-1", RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "none", Scope: "read write"}
	for _, m := range mutate {
		m(client)
	}
	if err := backend.RegisterClient(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	return client
}

// authorizeQuery is client-1's authorization request.
func authorizeQuery() string {
	return "/authorize?" + url.Values{
		"response_type":  {"code"},
		"client_id":      {"client-1"},
		"redirect_uri":   {testRedirect},
		"code_challenge": {challengeOf(testVerifier)},
		"state":          {"st"},
	}.Encode()
}

// issueCode runs client-1's authorization request and returns the code.
func (s *testServer) issueCode() string {
	s.t.Helper()
	rec := s.do(http.MethodGet, authorizeQuery(), nil)
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil || location.Query().Get("code") == "" {
		s.t.Fatalf("no code: %d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	return location.Query().Get("code")
}

// codeExchange is client-1's token request for code.
func codeExchange(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"client-1"},
		"code":          {code},
		"redirect_uri":  {testRedirect},
		"code_verifier": {testVerifier},
	}
}

func TestNewProviderRefusesBadURLs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts oauth.Options
		want string
	}{
		{"no base URL", oauth.Options{}, "BaseURL"},
		{"not http", oauth.Options{BaseURL: "ftp://example.com"}, "BaseURL"},
		{"http on another host", oauth.Options{BaseURL: "http://example.com"}, "Issuer URL must be HTTPS"},
		{"fragment", oauth.Options{BaseURL: "https://example.com/#x"}, "fragment"},
		{"query", oauth.Options{BaseURL: "https://example.com/?x"}, "query"},
		{"bad issuer", oauth.Options{BaseURL: "https://example.com", IssuerURL: "issuer"}, "IssuerURL"},
		{"bad documentation", oauth.Options{BaseURL: "https://example.com", ServiceDocumentationURL: "mailto:x@y"}, "ServiceDocumentationURL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := oauth.NewProvider(newScriptedBackend(), c.opts)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("NewProvider = %v, want an error about %s", err, c.want)
			}
		})
	}
}

func TestNewProviderAcceptsLoopbackHTTP(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"http://localhost:8000", "http://127.0.0.1", "http://[::1]:9000"} {
		if _, err := oauth.NewProvider(newScriptedBackend(), oauth.Options{BaseURL: base}); err != nil {
			t.Errorf("NewProvider(%q) = %v", base, err)
		}
	}
}

func TestMetadataAdvertisesTheOptions(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, newScriptedBackend(), oauth.Options{
		IdentityAssertion:        true,
		CIMD:                     oauth.NewCIMDManager(oauth.CIMDOptions{}),
		TokenEndpointAuthMethods: []string{"none", "private_key_jwt"},
		ClientRegistration:       oauth.ClientRegistrationOptions{ValidScopes: []string{}},
	})
	rec := s.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	want := `{"issuer":"http://localhost:8000/","authorization_endpoint":"http://localhost:8000/authorize","token_endpoint":"http://localhost:8000/token",` +
		`"scopes_supported":[],"response_types_supported":["code"],` +
		`"grant_types_supported":["authorization_code","refresh_token","urn:ietf:params:oauth:grant-type:jwt-bearer"],` +
		`"token_endpoint_auth_methods_supported":["none","private_key_jwt"],"code_challenge_methods_supported":["S256"],` +
		`"client_id_metadata_document_supported":true,"authorization_response_iss_parameter_supported":true,` +
		`"authorization_grant_profiles_supported":["urn:ietf:params:oauth:grant-profile:id-jag"]}`
	if got := rec.Body.String(); got != want {
		t.Errorf("metadata =\n%s\nwant\n%s", got, want)
	}
}

func TestProviderAccessors(t *testing.T) {
	t.Parallel()
	provider, err := oauth.NewProvider(newScriptedBackend(), oauth.Options{BaseURL: "https://example.com/api/", IssuerURL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider.Issuer(); got != "https://example.com/" {
		t.Errorf("Issuer = %q", got)
	}
	if got := provider.EndpointURL("/token"); got != "https://example.com/api/token" {
		t.Errorf("EndpointURL = %q", got)
	}
}

func TestScopesSupportedFallsBackToRequiredScopes(t *testing.T) {
	t.Parallel()
	provider, err := oauth.NewProvider(newScriptedBackend(), oauth.Options{BaseURL: "https://example.com", RequiredScopes: []string{"read"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider.ScopesSupported(); len(got) != 1 || got[0] != "read" {
		t.Errorf("ScopesSupported = %v", got)
	}
}

func TestVerifyToken(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	s := newTestServer(t, backend, oauth.Options{})
	rec := s.do(http.MethodPost, "/token", codeExchange(s.issueCode()))
	var tokens struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokens)
	token, err := s.provider.VerifyToken(context.Background(), tokens.AccessToken)
	if err != nil || token.ClientID != "client-1" || strings.Join(token.Scopes, " ") != "" {
		t.Errorf("VerifyToken = %+v, %v", token, err)
	}
	if _, err := s.provider.VerifyToken(context.Background(), "nope"); !errors.Is(err, fastmcp.ErrInvalidToken) {
		t.Errorf("VerifyToken(unknown) = %v, want ErrInvalidToken", err)
	}
	backend.loadAccess = func(context.Context, string) (*fastmcp.VerifiedToken, error) { return nil, errBackend }
	if _, err := s.provider.VerifyToken(context.Background(), "x"); !errors.Is(err, errBackend) {
		t.Errorf("VerifyToken with a failing backend = %v", err)
	}
}

func TestBodiesOverTheLimitAreRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, newScriptedBackend(), oauth.Options{ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true}, Revocation: true})
	for _, path := range []string{"/authorize", "/token", "/register", "/revoke"} {
		// A declared length over the limit is refused before the body
		// is read.
		big := s.do(http.MethodPost, path, url.Values{"x": {strings.Repeat("a", 4<<20)}})
		// A body without a declared length is refused once it passes
		// the limit.
		streamed := s.do(http.MethodPost, path, io.MultiReader(strings.NewReader("x="), strings.NewReader(strings.Repeat("a", 4<<20))), "Content-Type", "application/x-www-form-urlencoded")
		if big.Code != http.StatusRequestEntityTooLarge || streamed.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: %d and %d, want 413", path, big.Code, streamed.Code)
		}
	}
}

// failingReader fails every read, as a client that hangs up does.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestUnreadableBodiesAreServerErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, newScriptedBackend(), oauth.Options{ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true}, Revocation: true})
	for _, path := range []string{"/authorize", "/token", "/register", "/revoke"} {
		rec := s.do(http.MethodPost, path, failingReader{}, "Content-Type", "application/x-www-form-urlencoded")
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "reset") {
			t.Errorf("%s: %d %q, want 500 without the cause", path, rec.Code, rec.Body.String())
		}
	}
}

func TestPreflightRefusesPrivateNetworkAccess(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, newScriptedBackend(), oauth.Options{})
	rec := s.do(http.MethodOptions, "/token", nil, "Origin", "https://a.example", "Access-Control-Request-Method", "POST", "Access-Control-Request-Private-Network", "true")
	if rec.Code != http.StatusBadRequest || rec.Body.String() != "Disallowed CORS private-network" {
		t.Errorf("preflight = %d %q", rec.Code, rec.Body.String())
	}
}

func TestCORSEchoesTheOriginOfARequestWithCookies(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, newScriptedBackend(), oauth.Options{})
	rec := s.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil, "Origin", "https://a.example", "Cookie", "c=1")
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://a.example" {
		t.Errorf("Access-Control-Allow-Origin = %q", got)
	}
}

func TestWellKnownRoutesAtTheRoot(t *testing.T) {
	t.Parallel()
	provider, err := oauth.NewProvider(newScriptedBackend(), oauth.Options{BaseURL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range provider.WellKnownRoutes("/mcp") {
		paths = append(paths, r.Path)
	}
	want := "/.well-known/oauth-authorization-server /.well-known/openid-configuration /.well-known/oauth-protected-resource/mcp"
	if got := strings.Join(paths, " "); got != want {
		t.Errorf("paths = %s, want %s", got, want)
	}
}

func TestExpiredCodesAndRefreshTokensAreRefused(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	backend.loadCode = func(context.Context, *oauth.Client, string) (*oauth.AuthorizationCode, error) {
		return &oauth.AuthorizationCode{ClientID: "client-1", ExpiresAt: time.Now().Add(-time.Second)}, nil
	}
	backend.loadRefresh = func(context.Context, *oauth.Client, string) (*oauth.RefreshToken, error) {
		return &oauth.RefreshToken{ClientID: "client-1", ExpiresAt: time.Now().Add(-time.Second)}, nil
	}
	s := newTestServer(t, backend, oauth.Options{})
	code := s.do(http.MethodPost, "/token", codeExchange("c"))
	refresh := s.do(http.MethodPost, "/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {"r"}})
	if _, d := errorOf(t, code); code.Code != http.StatusUnauthorized || d != "authorization code has expired" {
		t.Errorf("expired code = %d %q", code.Code, d)
	}
	if _, d := errorOf(t, refresh); refresh.Code != http.StatusUnauthorized || d != "refresh token has expired" {
		t.Errorf("expired refresh token = %d %q", refresh.Code, d)
	}
}

func TestBackendFailuresAreServerErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		script func(b *scriptedBackend)
		form   url.Values
	}{
		{"get client", func(b *scriptedBackend) {
			b.getClient = func(context.Context, string) (*oauth.Client, error) { return nil, errBackend }
		}, codeExchange("c")},
		{"load code", func(b *scriptedBackend) {
			b.loadCode = func(context.Context, *oauth.Client, string) (*oauth.AuthorizationCode, error) { return nil, errBackend }
		}, codeExchange("c")},
		{"exchange code", func(b *scriptedBackend) {
			b.exchangeCode = func(context.Context, *oauth.Client, *oauth.AuthorizationCode) (*oauth.Token, error) {
				return nil, errBackend
			}
		}, nil},
		{"exchange code without tokens", func(b *scriptedBackend) {
			b.exchangeCode = func(context.Context, *oauth.Client, *oauth.AuthorizationCode) (*oauth.Token, error) { return nil, nil }
		}, nil},
		{"load refresh token", func(b *scriptedBackend) {
			b.loadRefresh = func(context.Context, *oauth.Client, string) (*oauth.RefreshToken, error) { return nil, errBackend }
		}, url.Values{"grant_type": {"refresh_token"}, "client_id": {"client-1"}, "refresh_token": {"r"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := newScriptedBackend()
			registeredClient(t, backend)
			s := newTestServer(t, backend, oauth.Options{})
			form := c.form
			if form == nil {
				form = codeExchange(s.issueCode())
			}
			c.script(backend)
			rec := s.do(http.MethodPost, "/token", form)
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errBackend.Error()) {
				t.Errorf("%d %q, want 500 without the cause", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestCodesAreRedeemedOnceAcrossReplicas(t *testing.T) {
	t.Parallel()
	shared := store.NewMemory()
	first := newTestServer(t, oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{}), oauth.Options{})
	second := newTestServer(t, oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{}), oauth.Options{})
	registeredClient(t, oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{}))
	code := first.issueCode()
	if rec := second.do(http.MethodPost, "/token", codeExchange(code)); rec.Code != http.StatusOK {
		t.Fatalf("first redemption = %d %q", rec.Code, rec.Body.String())
	}
	rec := first.do(http.MethodPost, "/token", codeExchange(code))
	if errCode, d := errorOf(t, rec); rec.Code != http.StatusUnauthorized || errCode != "invalid_grant" || d != "authorization code does not exist" {
		t.Errorf("second redemption from another replica = %d %s %q", rec.Code, errCode, d)
	}
}

func TestConcurrentRedemptionsGetOneToken(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	client := registeredClient(t, backend)
	s := newTestServer(t, backend, oauth.Options{})
	codeValue := s.issueCode()
	code, err := backend.StoreBackend.LoadAuthorizationCode(context.Background(), client, codeValue)
	if err != nil || code == nil {
		t.Fatal(code, err)
	}
	results := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := backend.StoreBackend.ExchangeAuthorizationCode(context.Background(), client, code)
			results <- err
		}()
	}
	succeeded := 0
	for range 8 {
		if <-results == nil {
			succeeded++
		}
	}
	if succeeded != 1 {
		t.Errorf("%d redemptions succeeded, want 1", succeeded)
	}
}

func TestPKCERefusesAnyOtherVerifier(t *testing.T) {
	t.Parallel()
	backend := newScriptedBackend()
	registeredClient(t, backend)
	s := newTestServer(t, backend, oauth.Options{})
	for _, verifier := range []string{"", strings.Repeat("a", 42), strings.Repeat("a", 44), strings.ToUpper(testVerifier), challengeOf(testVerifier)} {
		form := codeExchange(s.issueCode())
		form.Set("code_verifier", verifier)
		rec := s.do(http.MethodPost, "/token", form)
		if code, d := errorOf(t, rec); code != "invalid_grant" || d != "incorrect code_verifier" {
			t.Errorf("verifier %q = %s %q", verifier, code, d)
		}
	}
}
