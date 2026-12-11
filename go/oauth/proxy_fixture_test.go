package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// proxySigningKey is the JWT signing key the test proxies derive their
// key from, as the Python proxy in the interop tests does.
const proxySigningKey = "test-signing-key"

// proxyKey is the key oauth.DeriveSigningKey derives from proxySigningKey,
// which the test proxies sign with and a test forges their tokens with.
// The derivation runs PBKDF2 for a million rounds, which takes seconds
// under the race detector, so the proxies are given the key it derives.
const proxyKey = "2xoTorDFH12mTI5ip81htH7vx4LuwGHGDy7uSig-WvA="

func TestProxyKeyIsDerivedFromProxySigningKey(t *testing.T) {
	t.Parallel()
	key, err := oauth.DeriveSigningKey(oauth.SigningKeyOptions{JWTSigningKey: proxySigningKey})
	if string(key) != proxyKey || err != nil {
		t.Errorf("DeriveSigningKey = %q, %v, want %q", key, err, proxyKey)
	}
}

// quiet discards the warnings the proxies log about their test options.
var quiet = slog.New(slog.DiscardHandler)

// clock is a time a test moves forward.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// clockedVerifier refuses an upstream token that has expired by the
// test's clock, which the JWT verifier, on the real clock, would accept.
type clockedVerifier struct {
	oauth.TokenVerifier
	clock *clock
}

func (v clockedVerifier) VerifyToken(ctx context.Context, token string) (*fastmcp.VerifiedToken, error) {
	verified, err := v.TokenVerifier.VerifyToken(ctx, token)
	if err == nil && verified.ExpiresAt.Before(v.clock.Now()) {
		return nil, fastmcp.ErrInvalidToken
	}
	return verified, err
}

// proxyFixture is an Proxy in front of a fake identity provider,
// serving an MCP endpoint at /mcp from http://localhost:8000.
type proxyFixture struct {
	t       *testing.T
	idp     *authtest.IDP
	proxy   *oauth.Proxy
	store   store.Store
	clock   *clock
	handler http.Handler
	opts    oauth.ProxyOptions
}

// newProxyFixture builds the fixture, with mutate applied to the proxy's
// options.
func newProxyFixture(t *testing.T, mutate ...func(*oauth.ProxyOptions)) *proxyFixture {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: idp.JWKSURI(), Issuer: []string{idp.URL}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	f := &proxyFixture{t: t, idp: idp, store: store.NewMemory(), clock: &clock{now: time.Now()}}
	opts := oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: idp.AuthorizeURL(),
		UpstreamTokenEndpoint:         idp.TokenURL(),
		UpstreamRevocationEndpoint:    idp.RevocationURL(),
		UpstreamClientID:              "upstream-client",
		UpstreamClientSecret:          "upstream-secret",
		TokenVerifier:                 clockedVerifier{verifier, f.clock},
		BaseURL:                       "http://localhost:8000",
		Store:                         f.store,
		JWTSigningKeyBytes:            []byte(proxyKey),
		Consent:                       oauth.ConsentDisabled,
		// Most tests register clients with any redirect URI, which
		// a proxy without a consent page allows only when told to.
		InsecureAllowAnyClientRedirectURI: true,
		Now:                               f.clock.Now,
		Logger:                            quiet,
	}
	for _, m := range mutate {
		m(&opts)
	}
	f.opts = opts
	if f.proxy, err = oauth.NewProxy(opts); err != nil {
		t.Fatal(err)
	}
	f.handler = serveRoutes(f.proxy.Routes("/mcp"))
	return f
}

// do sends a request to the proxy.
func (f *proxyFixture) do(method, target string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	s := &testServer{t: f.t, handler: f.handler}
	return s.do(method, target, body)
}

// register registers a client with the proxy and returns its ID.
func (f *proxyFixture) register(metadata string) string {
	f.t.Helper()
	rec := f.do(http.MethodPost, "/register", metadata)
	var client struct {
		ClientID string `json:"client_id"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &client) != nil {
		f.t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	return client.ClientID
}

// registerClient registers a client that redirects to testRedirect.
func (f *proxyFixture) registerClient() string {
	f.t.Helper()
	return f.register(`{"redirect_uris": ["` + testRedirect + `"]}`)
}

// authorizeQuery is clientID's authorization request.
func proxyAuthorizeQuery(clientID string) string {
	return "/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {testRedirect},
		"code_challenge":        {challengeOf(testVerifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"client-state"},
	}.Encode()
}

// upstreamRedirect sends clientID's authorization request to the proxy
// and returns where the proxy sends the user.
func (f *proxyFixture) upstreamRedirect(clientID string) *url.URL {
	f.t.Helper()
	rec := f.do(http.MethodGet, proxyAuthorizeQuery(clientID), nil)
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil {
		f.t.Fatalf("authorize = %d %s", rec.Code, rec.Body.String())
	}
	return location
}

// callbackFor returns the callback request the identity provider sends
// the user back with, for an authorization at upstream.
func (f *proxyFixture) callbackFor(upstream *url.URL) string {
	f.t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(f.t.Context(), http.MethodGet, upstream.String(), http.NoBody)
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = resp.Body.Close()
	callback, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		f.t.Fatalf("upstream authorize = %d %v", resp.StatusCode, err)
	}
	return callback.RequestURI()
}

// authorize runs clientID's authorization through the identity provider
// and returns the redirect the client gets.
func (f *proxyFixture) authorize(clientID string) *url.URL {
	f.t.Helper()
	rec := f.do(http.MethodGet, f.callbackFor(f.upstreamRedirect(clientID)), nil)
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil {
		f.t.Fatalf("callback = %d %s", rec.Code, rec.Body.String())
	}
	return location
}

// code runs clientID's authorization and returns its code.
func (f *proxyFixture) code(clientID string) string {
	f.t.Helper()
	code := f.authorize(clientID).Query().Get("code")
	if code == "" {
		f.t.Fatal("no code")
	}
	return code
}

// proxyTokens is a token response.
type proxyTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
	raw          string
	status       int
}

// token sends a token request.
func (f *proxyFixture) token(form url.Values) proxyTokens {
	f.t.Helper()
	rec := f.do(http.MethodPost, "/token", form)
	tokens := proxyTokens{raw: rec.Body.String(), status: rec.Code}
	// A failure inside the server is plain text.
	if err := json.Unmarshal(rec.Body.Bytes(), &tokens); err != nil && rec.Code != http.StatusInternalServerError {
		f.t.Fatalf("token = %d %s", rec.Code, rec.Body.String())
	}
	return tokens
}

// exchange redeems clientID's code.
func (f *proxyFixture) exchange(clientID, code string) proxyTokens {
	f.t.Helper()
	form := codeExchange(code)
	form.Set("client_id", clientID)
	return f.token(form)
}

// refresh redeems clientID's refresh token.
func (f *proxyFixture) refresh(clientID, refreshToken string) proxyTokens {
	f.t.Helper()
	return f.token(url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {refreshToken}})
}

// login registers a client and runs its authorization and token request.
func (f *proxyFixture) login() (string, proxyTokens) {
	f.t.Helper()
	clientID := f.registerClient()
	tokens := f.exchange(clientID, f.code(clientID))
	if tokens.AccessToken == "" {
		f.t.Fatalf("no access token: %s", tokens.raw)
	}
	return clientID, tokens
}

// verify reports what the proxy makes of a token: the subject of the
// upstream token it names, or "refused".
func (f *proxyFixture) verify(token string) string {
	f.t.Helper()
	verified, err := f.proxy.VerifyToken(context.Background(), token)
	switch {
	case errors.Is(err, fastmcp.ErrInvalidToken):
		return "refused"
	case err != nil:
		return err.Error()
	}
	return verified.Subject
}

// forge signs claims with the test proxies' key, as the proxy would.
func forge(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(proxyKey))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// claimsOf decodes a token's claims without checking it.
func claimsOf(t *testing.T, token string) jwt.MapClaims {
	t.Helper()
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

// proxyOptions are the options f's proxy was built with.
func proxyOptions(f *proxyFixture) oauth.ProxyOptions {
	return f.opts
}

// hashOf is the key of a refresh token's records.
func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
