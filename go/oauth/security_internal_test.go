package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/auth/ssrf"
	"github.com/prefectlabs/fastmcp-go/store"
)

// These tests pin the fixes for the findings of the security review of
// this package, each against the attack the review reproduced.

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// routesOf serves a provider's routes for an MCP endpoint at /mcp.
func routesOf(t *testing.T, p *Provider) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range p.Routes("/mcp") {
		mux.Handle(r.Path, r.Handler)
	}
	return mux
}

// publicFlow runs the authorization code flow for a public client and
// returns the token response.
func publicFlow(t *testing.T, h http.Handler, clientID, redirectURI, extra string) map[string]any {
	t.Helper()
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirectURI}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	rec := serveCIMD(t, h, http.MethodGet, "/authorize?"+q.Encode()+extra, nil)
	location, _ := url.Parse(rec.Header().Get("Location"))
	tok := serveCIMD(t, h, http.MethodPost, "/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {location.Query().Get("code")}, "redirect_uri": {redirectURI}, "code_verifier": {verifier}})
	var out map[string]any
	_ = json.Unmarshal(tok.Body.Bytes(), &out)
	return out
}

// publicBackend is a store backend with the public client "pub".
func publicBackend(t *testing.T, s store.Store) *StoreBackend {
	t.Helper()
	backend := NewStoreBackend(s, StoreBackendOptions{})
	if err := backend.RegisterClient(t.Context(), &Client{ClientID: "pub", TokenEndpointAuthMethod: "none", RedirectURIs: []string{"http://localhost:3000/cb"}}); err != nil {
		t.Fatal(err)
	}
	return backend
}

// assertionFor is an assertion the IDP signs for clientID, expiring after
// lifetime.
func assertionFor(idp *authtest.IDP, clock *testClock, clientID, jti string, lifetime int64) string {
	now := clock.Now().Unix()
	return idp.Token(map[string]any{"iss": clientID, "sub": clientID, "aud": testAudience, "iat": now, "exp": now + lifetime, "jti": jti})
}

// clientWithKeys is a document client whose keys are the IDP's.
func clientWithKeys(clientID string, idp *authtest.IDP) *Client {
	return &Client{ClientID: clientID, CIMD: &CIMDDocument{ClientID: clientID, TokenEndpointAuthMethod: testAuthMethod, JWKSURI: idp.JWKSURI()}}
}

func TestOneClientCannotFillTheReplayCacheForAnother(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	m, victim, idp := jwksManager(t, clock)
	m.replay.maxPerClient, m.replay.max, m.replay.logger = 3, 100, discardLogger()
	attacker := clientWithKeys("https://attacker.example.com/cimd.json", idp)
	for i := range 3 {
		if err := m.ValidatePrivateKeyJWT(t.Context(), assertionFor(idp, clock, attacker.ClientID, "a"+strconv.Itoa(i), 300), attacker, testAudience); err != nil {
			t.Fatal(err)
		}
	}
	over := m.ValidatePrivateKeyJWT(t.Context(), assertionFor(idp, clock, attacker.ClientID, "a3", 300), attacker, testAudience)
	victimErr := m.ValidatePrivateKeyJWT(t.Context(), idpAssertion(idp, clock, "victim"), victim, testAudience)
	if messageOf(over) != "Server overloaded, please retry" || victimErr != nil {
		t.Errorf("attacker over its share = %v, victim = %v", over, victimErr)
	}
}

func TestAFullReplayCacheForgetsTheAssertionThatExpiresFirst(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	m, _, idp := jwksManager(t, clock)
	m.replay.maxPerClient, m.replay.max, m.replay.logger = 10, 3, discardLogger()
	short := clientWithKeys("https://short.example.com/cimd.json", idp)
	long := clientWithKeys("https://long.example.com/cimd.json", idp)
	steps := []struct {
		client   *Client
		jti      string
		lifetime int64
		want     string
	}{
		{short, "s1", 10, ""},
		{long, "l1", 300, ""},
		{long, "l2", 300, ""},
		// The cache is full: the next assertion is accepted, and s1,
		// which expires first, is forgotten.
		{long, "l3", 300, ""},
		{long, "l1", 300, "Assertion replay detected: jti l1 already used"},
		{short, "s1", 10, ""},
	}
	for _, s := range steps {
		err := m.ValidatePrivateKeyJWT(t.Context(), assertionFor(idp, clock, s.client.ClientID, s.jti, s.lifetime), s.client, testAudience)
		if messageOf(err) != s.want {
			t.Errorf("%s %s = %v, want %q", s.client.ClientID, s.jti, err, s.want)
		}
	}
}

func TestReplicasShareReplayStateThroughTheStore(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	shared := store.NewMemory()
	first, client, idp := jwksManager(t, clock)
	second, _, _ := jwksManager(t, clock)
	first.replay, second.replay = newReplayCache(shared, discardLogger()), newReplayCache(shared, discardLogger())
	assertion := idpAssertion(idp, clock, "once")
	errs := []error{
		first.ValidatePrivateKeyJWT(t.Context(), assertion, client, testAudience),
		second.ValidatePrivateKeyJWT(t.Context(), assertion, client, testAudience),
	}
	if errs[0] != nil || messageOf(errs[1]) != "Assertion replay detected: jti once already used" {
		t.Errorf("errors = %v", errs)
	}
}

// brokenStore fails every operation, as a store whose server is down does.
type brokenStore struct{ getWorks bool }

var errBrokenStore = errors.New("store unavailable")

func (s brokenStore) Get(context.Context, string, string) (json.RawMessage, bool, error) {
	if s.getWorks {
		return nil, false, nil
	}
	return nil, false, errBrokenStore
}

func (brokenStore) Put(context.Context, string, string, json.RawMessage, time.Duration) error {
	return errBrokenStore
}

func (brokenStore) Delete(context.Context, string, string) (bool, error) {
	return false, errBrokenStore
}

func TestAReplayStoreFailureIsNotAnAssertionRefusal(t *testing.T) {
	t.Parallel()
	for _, s := range []brokenStore{{getWorks: false}, {getWorks: true}} {
		clock := newTestClock()
		m, client, idp := jwksManager(t, clock)
		m.replay = newReplayCache(s, discardLogger())
		err := m.ValidatePrivateKeyJWT(t.Context(), idpAssertion(idp, clock, "j"), client, testAudience)
		var refusal *ClientAssertionError
		if !errors.Is(err, errBrokenStore) || errors.As(err, &refusal) {
			t.Errorf("error = %v, want the store's", err)
		}
	}
}

func TestAReplayStoreFailureAnswers500(t *testing.T) {
	t.Parallel()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	doc := withMember(documentFor(testDocURL), `"grant_types": ["authorization_code", "refresh_token"], "token_endpoint_auth_method": "private_key_jwt", "jwks": `+inlineJWKS(t, idp))
	host := newDocHost(t, respond(doc))
	m := managerFor(host, CIMDOptions{ReplayStore: brokenStore{}})
	p, err := NewProvider(NewStoreBackend(store.NewMemory(), StoreBackendOptions{}), Options{BaseURL: "https://server.example.com", CIMD: m})
	if err != nil {
		t.Fatal(err)
	}
	rec := serveCIMD(t, routesOf(t, p), http.MethodPost, "/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {"r"},
		"client_assertion_type": {assertionType}, "client_assertion": {idpAssertion(idp, newTestClock(), "j")},
	})
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "store") {
		t.Errorf("token = %d %q", rec.Code, rec.Body.String())
	}
}

// slowHost is a document host whose fetches wait until released, and
// which counts the fetches running.
type slowHost struct {
	release             chan struct{}
	active, peak, calls atomic.Int64
}

func (h *slowHost) send(ctx context.Context, _ string, _ http.Header, _ ...int) (*ssrf.Response, error) {
	h.calls.Add(1)
	n := h.active.Add(1)
	defer h.active.Add(-1)
	for {
		p := h.peak.Load()
		if n <= p || h.peak.CompareAndSwap(p, n) {
			break
		}
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.release:
		return nil, ssrf.ErrFetch
	}
}

func TestCIMDFetchesAreCapped(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		url  func(i int) string
		want int64
	}{
		{"across hosts", func(i int) string { return "https://slow" + strconv.Itoa(i) + ".example.com/cimd.json" }, cimdMaxFetches},
		{"on one host", func(i int) string { return "https://slow.example.com/cimd" + strconv.Itoa(i) + ".json" }, cimdMaxHostFetches},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				host := &slowHost{release: make(chan struct{})}
				f := &CIMDFetcher{send: host.send}
				var wg sync.WaitGroup
				for i := range 1000 {
					wg.Go(func() {
						// The caller hangs up at once, as an attacker would.
						ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
						defer cancel()
						_, _ = f.Fetch(ctx, c.url(i))
					})
				}
				wg.Wait()
				synctest.Wait()
				running := host.active.Load()
				close(host.release)
				synctest.Wait()
				if running != c.want || host.peak.Load() != c.want || host.active.Load() != 0 {
					t.Errorf("running %d, peak %d, after release %d, want %d", running, host.peak.Load(), host.active.Load(), c.want)
				}
			})
		})
	}
}

func TestABusyFetcherResolvesNoClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := &slowHost{release: make(chan struct{})}
		m := NewCIMDManager(CIMDOptions{Fetcher: &CIMDFetcher{send: host.send}, Logger: discardLogger()})
		for i := range cimdMaxHostFetches {
			go func() { _, _ = m.GetClient(t.Context(), "https://slow.example.com/"+strconv.Itoa(i)) }()
		}
		synctest.Wait()
		client, err := m.GetClient(t.Context(), "https://slow.example.com/another")
		close(host.release)
		synctest.Wait()
		if client != nil || err != nil || host.calls.Load() != cimdMaxHostFetches {
			t.Errorf("GetClient = %v, %v after %d fetches", client, err, host.calls.Load())
		}
	})
}

func TestAFailedFetchIsNotRepeatedForAWhile(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	host := &slowHost{release: make(chan struct{})}
	close(host.release)
	f := &CIMDFetcher{Now: clock.Now, send: host.send}
	steps := []time.Duration{0, cimdFailureLifetime - time.Second, 2 * time.Second}
	var calls []int64
	for _, advance := range steps {
		clock.Advance(advance)
		_, err := f.Fetch(t.Context(), testDocURL)
		if !errors.Is(err, ssrf.ErrFetch) {
			t.Errorf("Fetch = %v", err)
		}
		calls = append(calls, host.calls.Load())
	}
	if want := []int64{1, 1, 2}; !slices.Equal(calls, want) {
		t.Errorf("fetches after each call = %v, want %v", calls, want)
	}
}

func TestRememberedFailuresAreBounded(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	host := &slowHost{release: make(chan struct{})}
	close(host.release)
	f := &CIMDFetcher{Now: clock.Now, send: host.send, maxFailures: 2}
	for _, u := range []string{"https://a.example.com/x", "https://b.example.com/x", "https://c.example.com/x", "https://c.example.com/x"} {
		_, _ = f.Fetch(t.Context(), u)
	}
	clock.Advance(cimdFailureLifetime + time.Second)
	_, _ = f.Fetch(t.Context(), "https://d.example.com/x")
	_, _ = f.Fetch(t.Context(), "https://d.example.com/x")
	// c is fetched twice, as the table was full; d's failure is kept once
	// the expired ones are dropped.
	if host.calls.Load() != 5 {
		t.Errorf("fetches = %d, want 5", host.calls.Load())
	}
}

func TestDocumentsFollowTheRegistrationRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, members string
	}{
		{"the JWT bearer grant", `"grant_types": ["authorization_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"], "token_endpoint_auth_method": "none"`},
		{"no authorization code grant", `"grant_types": ["refresh_token"]`},
		{"no code response type", `"response_types": ["token"]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := managerFor(newDocHost(t, respond(withMember(documentFor(testDocURL), c.members))), CIMDOptions{Logger: discardLogger()})
			client, err := m.GetClient(t.Context(), testDocURL)
			if client != nil || err != nil {
				t.Errorf("GetClient = %+v, %v", client, err)
			}
		})
	}
}

// assertionBackend records the identity assertions it is asked to exchange.
type assertionBackend struct {
	*StoreBackend
	calls atomic.Int64
}

func (b *assertionBackend) ExchangeIdentityAssertion(context.Context, *Client, IdentityAssertionParams) (*Token, error) {
	b.calls.Add(1)
	return &Token{AccessToken: "issued"}, nil
}

func TestTheJWTBearerGrantNeedsAConfidentialClient(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		method        string
		publicClients bool
		status        int
		calls         int64
	}{
		{"public client", "none", false, http.StatusBadRequest, 0},
		{"public client allowed", "none", true, http.StatusOK, 1},
		{"confidential client", "client_secret_post", false, http.StatusOK, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			backend := &assertionBackend{StoreBackend: NewStoreBackend(store.NewMemory(), StoreBackendOptions{})}
			secret := ""
			if c.method != "none" {
				secret = "s3cret"
			}
			_ = backend.RegisterClient(t.Context(), &Client{ClientID: "c", ClientSecret: secret, TokenEndpointAuthMethod: c.method, GrantTypes: []string{GrantJWTBearer}})
			p, _ := NewProvider(backend, Options{BaseURL: "https://server.example.com", IdentityAssertion: true, IdentityAssertionPublicClients: c.publicClients})
			rec := serveCIMD(t, routesOf(t, p), http.MethodPost, "/token", url.Values{"grant_type": {GrantJWTBearer}, "client_id": {"c"}, "client_secret": {secret}, "assertion": {"id.jag.x"}})
			if rec.Code != c.status || backend.calls.Load() != c.calls {
				t.Errorf("token = %d %s, backend calls %d", rec.Code, rec.Body.String(), backend.calls.Load())
			}
			if c.status == http.StatusBadRequest && !strings.Contains(rec.Body.String(), `"error":"unauthorized_client","error_description":"The JWT bearer grant requires a confidential client"`) {
				t.Errorf("body = %s", rec.Body.String())
			}
		})
	}
}

func TestDocumentClientsGetOnlyTheRegistrationScopes(t *testing.T) {
	t.Parallel()
	host := newDocHost(t, respond(withMember(documentFor(testDocURL), `"scope": "admin read"`)))
	p, _ := NewProvider(NewStoreBackend(store.NewMemory(), StoreBackendOptions{}), Options{
		BaseURL:            "https://server.example.com",
		ClientRegistration: ClientRegistrationOptions{Enabled: true, ValidScopes: []string{"read"}},
		CIMD:               managerFor(host, CIMDOptions{}),
	})
	tokens := publicFlow(t, routesOf(t, p), testDocURL, "http://localhost:5555/callback", "&scope=read")
	admin := serveCIMD(t, routesOf(t, p), http.MethodGet, "/authorize?"+url.Values{"response_type": {"code"}, "client_id": {testDocURL}, "redirect_uri": {"http://localhost:5555/callback"}, "code_challenge": {"c"}, "scope": {"admin"}}.Encode(), nil)
	location, _ := url.Parse(admin.Header().Get("Location"))
	if tokens["scope"] != "read" || location.Query().Get("error") != "invalid_scope" {
		t.Errorf("read flow scope %v; admin request %q", tokens["scope"], admin.Header().Get("Location"))
	}
}

func TestIsCIMDClientIDRefusesWhatTheDraftForbids(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id   string
		want bool
	}{
		{"https://client.example.com/oauth/client.json", true},
		{"https://client.example.com/a?b=c", true},
		{"https://trusted-bank.example.com@evil.example.com/cimd.json", false},
		{"https://user:pass@evil.example.com/cimd.json", false},
		{"https://evil.example.com/cimd.json#frag", false},
		{"https://evil.example.com/cimd.json#", false},
		{"https://evil.example.com/a/../cimd.json", false},
		{"https://evil.example.com/./cimd.json", false},
		{"https://evil.example.com/a/%2e%2e/cimd.json", false},
		{`https://evil.example.com\@good.example.com/cimd.json`, false},
		{"https://evil.example.com/cimd json", false},
	}
	for _, c := range cases {
		if got := IsCIMDClientID(c.id); got != c.want {
			t.Errorf("IsCIMDClientID(%q) = %v, want %v", c.id, got, c.want)
		}
	}
}

func TestRegistrationKeepsNoKeysAndRefusesALargeBody(t *testing.T) {
	t.Parallel()
	backend := NewStoreBackend(store.NewMemory(), StoreBackendOptions{})
	p, _ := NewProvider(backend, Options{BaseURL: "https://server.example.com", ClientRegistration: ClientRegistrationOptions{Enabled: true}})
	h := routesOf(t, p)
	register := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://server.example.com/register", strings.NewReader(body)))
		return rec
	}
	keys := register(`{"redirect_uris": ["http://localhost:1/cb"], "jwks": {"keys": []}, "jwks_uri": "https://keys.example.com/jwks"}`)
	var c Client
	_ = json.Unmarshal(keys.Body.Bytes(), &c)
	stored, _ := backend.GetClient(t.Context(), c.ClientID)
	large := register(`{"redirect_uris": ["http://localhost:1/cb"], "client_name": "` + strings.Repeat("A", maxRegistrationSize) + `"}`)
	if keys.Code != http.StatusCreated || strings.Contains(keys.Body.String(), "jwks") || stored == nil || stored.JWKS != nil || stored.JWKSURI != "" {
		t.Errorf("registration with keys = %d %s; stored %+v", keys.Code, keys.Body.String(), stored)
	}
	if large.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large registration = %d", large.Code)
	}
}

func TestRevocationNeedsNoClientSecretField(t *testing.T) {
	t.Parallel()
	backend := publicBackend(t, store.NewMemory())
	p, _ := NewProvider(backend, Options{BaseURL: "https://server.example.com", Revocation: true})
	h := routesOf(t, p)
	access, _ := publicFlow(t, h, "pub", "http://localhost:3000/cb", "")["access_token"].(string)
	rec := serveCIMD(t, h, http.MethodPost, "/revoke", url.Values{"client_id": {"pub"}, "token": {access}})
	missing := serveCIMD(t, h, http.MethodPost, "/revoke", url.Values{"client_id": {"pub"}})
	token, _ := p.VerifyToken(t.Context(), access)
	if rec.Code != http.StatusOK || token != nil {
		t.Errorf("revoke = %d %s; token still valid: %v", rec.Code, rec.Body.String(), token != nil)
	}
	if missing.Body.String() != `{"error":"invalid_request","error_description":"token: Field required"}` {
		t.Errorf("revoke without token = %s", missing.Body.String())
	}
}

func TestVerifyTokenRefusesATokenForAnotherResource(t *testing.T) {
	t.Parallel()
	shared := store.NewMemory()
	a, _ := NewProvider(publicBackend(t, shared), Options{BaseURL: "https://a.example.com"})
	b, _ := NewProvider(NewStoreBackend(shared, StoreBackendOptions{}), Options{BaseURL: "https://b.example.com"})
	ha, _ := routesOf(t, a), routesOf(t, b)
	cases := []struct {
		name     string
		provider *Provider
		resource string
		valid    bool
	}{
		{"no resource", a, "", true},
		{"this server", a, "&resource=" + url.QueryEscape("https://a.example.com/mcp"), true},
		{"another server", a, "&resource=" + url.QueryEscape("https://elsewhere.example.com/mcp"), false},
		{"this server's token at another", b, "&resource=" + url.QueryEscape("https://a.example.com/mcp"), false},
	}
	for _, c := range cases {
		access, _ := publicFlow(t, ha, "pub", "http://localhost:3000/cb", c.resource)["access_token"].(string)
		token, err := c.provider.VerifyToken(t.Context(), access)
		if (token != nil) != c.valid || (err != nil) == c.valid {
			t.Errorf("%s: VerifyToken = %v, %v", c.name, token, err)
		}
	}
}

func TestVerifyTokenRefusesAResourceBeforeRoutesAreServed(t *testing.T) {
	t.Parallel()
	backend := publicBackend(t, store.NewMemory())
	p, _ := NewProvider(backend, Options{BaseURL: "https://a.example.com"})
	tokens, _ := backend.issue(t.Context(), &Client{ClientID: "pub"}, nil, "https://a.example.com/mcp", "")
	_, err := p.VerifyToken(t.Context(), tokens.AccessToken)
	if !errors.Is(err, fastmcp.ErrInvalidToken) {
		t.Errorf("VerifyToken = %v", err)
	}
}

func TestAnExpiredAccessTokenKeepsItsRefreshToken(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	backend := NewStoreBackend(store.NewMemory(), StoreBackendOptions{Now: now})
	client := &Client{ClientID: "c", TokenEndpointAuthMethod: "none"}
	tokens, err := backend.issue(t.Context(), client, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	offset.Store(int64(time.Hour + time.Second))
	access, _ := backend.LoadAccessToken(t.Context(), tokens.AccessToken)
	offset.Store(0)
	refresh, _ := backend.LoadRefreshToken(t.Context(), client, tokens.RefreshToken)
	if access != nil || refresh == nil {
		t.Errorf("access %v, refresh %v; want the refresh token kept", access, refresh)
	}
}

func TestRegistrationRefusesUnsafeRedirectURIs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		uri, applicationType string
		status               int
	}{
		{"javascript:alert(document.domain)//", "", http.StatusBadRequest},
		{"data:text/html,<script>alert(1)</script>", "", http.StatusBadRequest},
		{"file:///etc/passwd", "", http.StatusBadRequest},
		{"vbscript:x", "", http.StatusBadRequest},
		{"http://app.example.com/cb", "", http.StatusBadRequest},
		{"http://localhost:3000/cb", "web", http.StatusBadRequest},
		{"http://localhost:3000/cb", "", http.StatusCreated},
		{"http://127.0.0.1:3000/cb", "native", http.StatusCreated},
		{"com.example.app:/oauth/callback", "", http.StatusCreated},
		{"https://app.example.com/cb", "web", http.StatusCreated},
	}
	p, _ := NewProvider(NewStoreBackend(store.NewMemory(), StoreBackendOptions{}), Options{BaseURL: "https://server.example.com", ClientRegistration: ClientRegistrationOptions{Enabled: true}})
	h := routesOf(t, p)
	for _, c := range cases {
		body, _ := json.Marshal(map[string]any{"redirect_uris": []string{c.uri}, "token_endpoint_auth_method": "none", "application_type": cmpOrNative(c.applicationType)})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://server.example.com/register", strings.NewReader(string(body))))
		if rec.Code != c.status {
			t.Errorf("%s (%s) = %d %s", c.uri, c.applicationType, rec.Code, rec.Body.String())
		}
		if c.status == http.StatusBadRequest && !strings.Contains(rec.Body.String(), `"error":"invalid_redirect_uri"`) {
			t.Errorf("%s: body = %s", c.uri, rec.Body.String())
		}
	}
}

func cmpOrNative(applicationType string) string {
	if applicationType == "" {
		return "native"
	}
	return applicationType
}

func TestRedirectsCarryTheIssuerUnlessTurnedOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		omit bool
		want string
	}{
		{false, "https://server.example.com/"},
		{true, ""},
	}
	for _, c := range cases {
		backend := publicBackend(t, store.NewMemory())
		p, _ := NewProvider(backend, Options{BaseURL: "https://server.example.com", OmitIssuerFromRedirects: c.omit})
		rec := serveCIMD(t, routesOf(t, p), http.MethodGet, "/authorize?"+url.Values{"response_type": {"code"}, "client_id": {"pub"}, "code_challenge": {"c"}}.Encode(), nil)
		location, _ := url.Parse(rec.Header().Get("Location"))
		if got := location.Query().Get("iss"); got != c.want {
			t.Errorf("omit %v: iss = %q, want %q", c.omit, got, c.want)
		}
	}
}

func TestAssertionErrorsCarryNoDocumentText(t *testing.T) {
	t.Parallel()
	cases := []string{
		`{"kty": "text-from-the-fetched-document"}`,
		`{"kty": "EC", "crv": "text-from-the-fetched-document"}`,
	}
	for _, key := range cases {
		doc := withMember(documentFor(testDocURL), `"token_endpoint_auth_method": "private_key_jwt", "jwks": {"keys": [`+key+`]}`)
		h := cimdProvider(t, newDocHost(t, respond(doc)))
		rec := serveCIMD(t, h, http.MethodPost, "/token", url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {"r"}, "client_id": {testDocURL},
			"client_assertion_type": {assertionType}, "client_assertion": {unsignedJWT(`{"alg":"ES256"}`, `{"sub":"x"}`)},
		})
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "text-from") {
			t.Errorf("token = %d %s", rec.Code, rec.Body.String())
		}
	}
}

// failingPolicy fails as a policy that looks redirect URIs up in a
// database might.
type failingPolicy struct{}

func (failingPolicy) ValidateRedirectURI(*Client, *string) (string, error) {
	return "", errors.New(`pq: connection to 10.0.0.5:5432 failed: password authentication failed for user "oauth"`)
}

// policyBackend gives every client ID a client with failingPolicy.
type policyBackend struct{ *StoreBackend }

func (policyBackend) GetClient(_ context.Context, id string) (*Client, error) {
	return &Client{ClientID: id, RedirectPolicy: failingPolicy{}}, nil
}

func TestARedirectPolicyFailureIsNotSentToTheClient(t *testing.T) {
	t.Parallel()
	p, _ := NewProvider(policyBackend{NewStoreBackend(store.NewMemory(), StoreBackendOptions{})}, Options{BaseURL: "https://server.example.com"})
	rec := serveCIMD(t, routesOf(t, p), http.MethodGet, "/authorize?"+url.Values{"response_type": {"code"}, "client_id": {"x"}, "code_challenge": {"x"}}.Encode(), nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "pq") {
		t.Errorf("authorize = %d %s", rec.Code, rec.Body.String())
	}
}

func TestClientSecretsAreStoredHashed(t *testing.T) {
	t.Parallel()
	rs := &recordingStore{Memory: store.NewMemory()}
	backend := NewStoreBackend(rs, StoreBackendOptions{})
	p, _ := NewProvider(backend, Options{BaseURL: "https://server.example.com", ClientRegistration: ClientRegistrationOptions{Enabled: true}})
	h := routesOf(t, p)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://server.example.com/register", strings.NewReader(`{"redirect_uris": ["http://localhost:1/cb"]}`)))
	var c Client
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	wrong := serveCIMD(t, h, http.MethodPost, "/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}, "client_id": {c.ClientID}, "client_secret": {"wrong"}})
	right := serveCIMD(t, h, http.MethodPost, "/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r"}, "client_id": {c.ClientID}, "client_secret": {c.ClientSecret}})
	if c.ClientSecret == "" || strings.Contains(strings.Join(rs.values(), "\n"), c.ClientSecret) {
		t.Errorf("the store holds the secret %q", c.ClientSecret)
	}
	if !strings.Contains(wrong.Body.String(), "Invalid client_secret") || !strings.Contains(right.Body.String(), "refresh token does not exist") {
		t.Errorf("wrong secret %s; right secret %s", wrong.Body.String(), right.Body.String())
	}
}

// recordingStore is a memory store that keeps every value written to it.
type recordingStore struct {
	*store.Memory
	mu      sync.Mutex
	written []string
}

func (s *recordingStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	s.mu.Lock()
	s.written = append(s.written, string(value))
	s.mu.Unlock()
	return s.Memory.Put(ctx, collection, key, value, ttl)
}

func (s *recordingStore) values() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.written...)
}

func TestARedeemedCodeRedeemedAgainRevokesItsTokens(t *testing.T) {
	t.Parallel()
	backend := publicBackend(t, store.NewMemory())
	client, _ := backend.GetClient(t.Context(), "pub")
	location, _ := backend.Authorize(t.Context(), client, AuthorizationParams{RedirectURI: "http://localhost:3000/cb"})
	u, _ := url.Parse(location)
	code, _ := backend.LoadAuthorizationCode(t.Context(), client, u.Query().Get("code"))
	tokens, _ := backend.ExchangeAuthorizationCode(t.Context(), client, code)
	again, _ := backend.LoadAuthorizationCode(t.Context(), client, code.Code)
	access, _ := backend.LoadAccessToken(t.Context(), tokens.AccessToken)
	refresh, _ := backend.LoadRefreshToken(t.Context(), client, tokens.RefreshToken)
	if again != nil || access != nil || refresh != nil {
		t.Errorf("after reuse: code %v, access %v, refresh %v", again, access, refresh)
	}
}

func TestAReusedRefreshTokenRevokesItsSuccessors(t *testing.T) {
	t.Parallel()
	backend := publicBackend(t, store.NewMemory())
	client := &Client{ClientID: "pub"}
	first, _ := backend.issue(t.Context(), client, nil, "", "")
	ctx := t.Context()
	refresh, _ := backend.LoadRefreshToken(ctx, client, first.RefreshToken)
	second, _ := backend.ExchangeRefreshToken(ctx, client, refresh, nil)
	refresh, _ = backend.LoadRefreshToken(ctx, client, second.RefreshToken)
	third, _ := backend.ExchangeRefreshToken(ctx, client, refresh, nil)
	// An attacker replays the first refresh token, which was rotated.
	replayed, _ := backend.LoadRefreshToken(ctx, client, first.RefreshToken)
	access, _ := backend.LoadAccessToken(ctx, third.AccessToken)
	latest, _ := backend.LoadRefreshToken(ctx, client, third.RefreshToken)
	if replayed != nil || access != nil || latest != nil {
		t.Errorf("after reuse: replayed %v, latest access %v, latest refresh %v", replayed, access, latest)
	}
}

func TestSecretMatchesThePlainSecretOrItsHash(t *testing.T) {
	t.Parallel()
	cases := []struct {
		client    Client
		presented string
		want      bool
	}{
		{Client{ClientSecret: "s3cret"}, "s3cret", true},
		{Client{ClientSecret: "s3cret"}, "wrong", false},
		{Client{ClientSecretSHA256: hashed("s3cret")}, "s3cret", true},
		{Client{ClientSecretSHA256: hashed("s3cret")}, "wrong", false},
	}
	for _, c := range cases {
		if got := c.client.secretMatches(c.presented); got != c.want {
			t.Errorf("%+v matches %q = %v", c.client, c.presented, got)
		}
	}
}

func TestFetchLimitsAURLItCannotParseByTheWholeURL(t *testing.T) {
	t.Parallel()
	host := &slowHost{release: make(chan struct{})}
	close(host.release)
	f := &CIMDFetcher{send: host.send}
	if _, err := f.Fetch(t.Context(), "https://bad host/%zz"); !errors.Is(err, ssrf.ErrFetch) {
		t.Errorf("Fetch = %v", err)
	}
}
