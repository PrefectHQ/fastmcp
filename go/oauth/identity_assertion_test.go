package oauth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// enterpriseIDP is an enterprise identity provider that issues ID-JAGs,
// over TLS, with an OpenID Connect discovery document and a JWKS.
type enterpriseIDP struct {
	*httptest.Server
	key       *rsa.PrivateKey
	discovery atomic.Int32
	broken    atomic.Bool
}

// enterpriseKeys are two signing keys, made once since RSA key
// generation is slow: the first for every IDP, the second for forgeries.
var enterpriseKeys = sync.OnceValue(func() [2]*rsa.PrivateKey {
	var keys [2]*rsa.PrivateKey
	for i := range keys {
		keys[i], _ = rsa.GenerateKey(rand.Reader, 2048)
	}
	return keys
})

func newEnterpriseIDP(t *testing.T) *enterpriseIDP {
	t.Helper()
	idp := &enterpriseIDP{key: enterpriseKeys()[0]}
	idp.Server = httptest.NewTLSServer(http.HandlerFunc(idp.serve))
	t.Cleanup(idp.Close)
	return idp
}

func (idp *enterpriseIDP) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		idp.discovery.Add(1)
		if idp.broken.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                idp.URL,
			"authorization_endpoint":                idp.URL + "/authorize",
			"token_endpoint":                        idp.URL + "/token",
			"jwks_uri":                              idp.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	case "/jwks":
		pub := idp.key.PublicKey
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": "idjag", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// assertion signs an ID-JAG with the IDP's key, with typ and claims.
func (idp *enterpriseIDP) assertion(t *testing.T, typ any, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"], token.Header["typ"] = "idjag", typ
	signed, err := token.SignedString(idp.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

// idJAGFixture is a proxy that trusts an enterprise IDP's assertions,
// with a client registered.
type idJAGFixture struct {
	*proxyFixture
	enterprise *enterpriseIDP
	clientID   string
}

func newIDJAGFixture(t *testing.T, mutate ...func(*oauth.IdentityAssertion)) *idJAGFixture {
	t.Helper()
	return newIDJAGFixtureWith(t, func(*oauth.ProxyOptions) {}, mutate...)
}

// newIDJAGFixtureWith builds the fixture with proxy applied to the
// proxy's options.
func newIDJAGFixtureWith(t *testing.T, proxy func(*oauth.ProxyOptions), mutate ...func(*oauth.IdentityAssertion)) *idJAGFixture {
	t.Helper()
	enterprise := newEnterpriseIDP(t)
	config := &oauth.IdentityAssertion{
		TrustedIssuers: []string{enterprise.URL},
		RequiredScopes: []string{"read"},
		HTTPClient:     enterprise.Client(),
		PublicClients:  true,
	}
	for _, m := range mutate {
		m(config)
	}
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.IdentityAssertion = config }, proxy)
	return &idJAGFixture{proxyFixture: f, enterprise: enterprise, clientID: f.registerClient()}
}

// claims are a valid ID-JAG's claims for the fixture's client, with
// changes applied: a nil value removes a claim, and a time.Duration is
// that long from now. The proxy checks iat on
// the test's clock and exp on the real one, through auth.JWTVerifier, so
// the test's clock is first moved up to the real time: building the
// fixture can take a minute under the race detector.
func (f *idJAGFixture) claims(changes jwt.MapClaims) jwt.MapClaims {
	wall := time.Now()
	if behind := wall.Sub(f.clock.Now()); behind > 0 {
		f.clock.advance(behind)
	}
	now := wall.Unix()
	claims := jwt.MapClaims{
		"iss":       f.enterprise.URL,
		"sub":       "alice@acme.example",
		"aud":       "http://localhost:8000/",
		"client_id": f.clientID,
		"resource":  "http://localhost:8000/mcp",
		"jti":       rand.Text(),
		"iat":       now,
		"exp":       now + 60,
		"scope":     "read write",
	}
	for name, value := range changes {
		switch v := value.(type) {
		case nil:
			delete(claims, name)
		case time.Duration:
			claims[name] = now + int64(v/time.Second)
		default:
			claims[name] = value
		}
	}
	return claims
}

// present sends an assertion to the token endpoint as clientID, with
// extra form values.
func (f *idJAGFixture) present(clientID, assertion string, extra ...string) proxyTokens {
	f.t.Helper()
	form := url.Values{"grant_type": {oauth.GrantJWTBearer}, "assertion": {assertion}, "client_id": {clientID}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	return f.token(form)
}

// exchange presents a valid assertion with changes, signed with typ
// oauth-id-jag+jwt.
func (f *idJAGFixture) exchange(changes jwt.MapClaims, extra ...string) proxyTokens {
	f.t.Helper()
	return f.present(f.clientID, f.enterprise.assertion(f.t, "oauth-id-jag+jwt", f.claims(changes)), extra...)
}

func TestIdentityAssertionIssuesATokenForTheSubject(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	tokens := f.exchange(nil)
	if tokens.status != http.StatusOK || tokens.RefreshToken != "" || tokens.ExpiresIn != 300 || tokens.Scope != "read write" {
		t.Fatalf("exchange = %d %s", tokens.status, tokens.raw)
	}
	verified, err := f.proxy.VerifyToken(t.Context(), tokens.AccessToken)
	if err != nil || verified.Subject != "alice@acme.example" || verified.ClientID != f.clientID || strings.Join(verified.Scopes, " ") != "read write" {
		t.Errorf("VerifyToken = %+v, %v", verified, err)
	}
}

// Each check SEP-990 and RFC 7523 ask for refuses with invalid_grant,
// and a fixed description that does not say which check failed.
func TestIdentityAssertionRefusesInvalidAssertions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		typ     any
		changes jwt.MapClaims
	}{
		{"wrong typ", "JWT", nil},
		{"no typ", nil, nil},
		{"untrusted issuer", "oauth-id-jag+jwt", jwt.MapClaims{"iss": "https://evil.example"}},
		{"wrong audience", "oauth-id-jag+jwt", jwt.MapClaims{"aud": "https://other.example"}},
		{"expired", "oauth-id-jag+jwt", jwt.MapClaims{"iat": -600 * time.Second, "exp": -300 * time.Second}},
		{"no exp", "oauth-id-jag+jwt", jwt.MapClaims{"exp": nil}},
		{"lasting too long", "oauth-id-jag+jwt", jwt.MapClaims{"exp": 600 * time.Second}},
		{"lasting too long without iat", "oauth-id-jag+jwt", jwt.MapClaims{"iat": nil, "exp": 600 * time.Second}},
		{"issued in the future", "oauth-id-jag+jwt", jwt.MapClaims{"iat": 120 * time.Second, "exp": 180 * time.Second}},
		{"not yet valid", "oauth-id-jag+jwt", jwt.MapClaims{"nbf": 120 * time.Second}},
		{"iat not a number", "oauth-id-jag+jwt", jwt.MapClaims{"iat": "yesterday"}},
		{"no subject", "oauth-id-jag+jwt", jwt.MapClaims{"sub": nil}},
		{"no required scope", "oauth-id-jag+jwt", jwt.MapClaims{"scope": "write"}},
		{"another client", "oauth-id-jag+jwt", jwt.MapClaims{"client_id": "someone-else"}},
		{"no client", "oauth-id-jag+jwt", jwt.MapClaims{"client_id": nil}},
		{"another resource", "oauth-id-jag+jwt", jwt.MapClaims{"resource": "https://other.example/mcp"}},
		{"no resource", "oauth-id-jag+jwt", jwt.MapClaims{"resource": nil}},
		{"no jti", "oauth-id-jag+jwt", jwt.MapClaims{"jti": nil}},
		{"jti not a string", "oauth-id-jag+jwt", jwt.MapClaims{"jti": []string{"a"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newIDJAGFixture(t)
			tokens := f.present(f.clientID, f.enterprise.assertion(t, c.typ, f.claims(c.changes)))
			if tokens.status != http.StatusUnauthorized || tokens.Error != "invalid_grant" || tokens.Description != "Invalid identity assertion" {
				t.Errorf("exchange = %d %s", tokens.status, tokens.raw)
			}
		})
	}
}

func TestIdentityAssertionRefusesMalformedAndForgedAssertions(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	other := &enterpriseIDP{Server: f.enterprise.Server, key: enterpriseKeys()[1]}
	header := base64.RawURLEncoding.EncodeToString([]byte(`["not","an","object"]`))
	cases := map[string]string{
		"not a JWT":            "not-a-jwt",
		"header not base64":    "!!!.e30.sig",
		"header not an object": header + ".e30.sig",
		"another key":          other.assertion(t, "oauth-id-jag+jwt", f.claims(nil)),
	}
	for name, assertion := range cases {
		if tokens := f.present(f.clientID, assertion); tokens.Error != "invalid_grant" {
			t.Errorf("%s: exchange = %d %s", name, tokens.status, tokens.raw)
		}
	}
}

// gatedStore is a memory store whose reads of the jti collection wait
// until presenters of them have all read, so a check that reads before it
// writes sees every presentation as the first.
type gatedStore struct {
	*store.Memory
	arrived  atomic.Int32
	everyone chan struct{}
}

func (s *gatedStore) Get(ctx context.Context, collection, key string) (json.RawMessage, bool, error) {
	if collection == "mcp-id-jag-jtis" {
		if s.arrived.Add(1) == presenters {
			close(s.everyone)
		}
		<-s.everyone
	}
	return s.Memory.Get(ctx, collection, key)
}

// presenters is how many requests present one assertion at once.
const presenters = 16

// Of many presentations of one assertion at once, only one gets a token.
func TestIdentityAssertionIsAcceptedOnceWhenPresentedAtOnce(t *testing.T) {
	t.Parallel()
	s := &gatedStore{Memory: store.NewMemory(), everyone: make(chan struct{})}
	f := newIDJAGFixtureWith(t, func(o *oauth.ProxyOptions) { o.Store = s })
	assertion := f.enterprise.assertion(t, "oauth-id-jag+jwt", f.claims(nil))
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range presenters {
		wg.Go(func() {
			if f.present(f.clientID, assertion).status == http.StatusOK {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Errorf("%d of %d presentations got a token, want 1", accepted.Load(), presenters)
	}
}

func TestIdentityAssertionIsAcceptedOnce(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	assertion := f.enterprise.assertion(t, "oauth-id-jag+jwt", f.claims(nil))
	first, second := f.present(f.clientID, assertion), f.present(f.clientID, assertion)
	if first.status != http.StatusOK || second.Error != "invalid_grant" {
		t.Errorf("first = %s, second = %s", first.raw, second.raw)
	}
}

// An assertion presented by the wrong client is refused before its jti is
// recorded, so the client it names can still use it.
func TestIdentityAssertionForAnotherClientIsNotSpent(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	assertion := f.enterprise.assertion(t, "oauth-id-jag+jwt", f.claims(nil))
	wrong := f.present(f.registerClient(), assertion)
	right := f.present(f.clientID, assertion)
	if wrong.Error != "invalid_grant" || right.status != http.StatusOK {
		t.Errorf("wrong client = %s, right client = %s", wrong.raw, right.raw)
	}
}

func TestIdentityAssertionAcceptsTheIssuerWithOrWithoutASlash(t *testing.T) {
	t.Parallel()
	for _, aud := range []string{"http://localhost:8000", "http://localhost:8000/"} {
		f := newIDJAGFixture(t)
		if tokens := f.exchange(jwt.MapClaims{"aud": aud}); tokens.status != http.StatusOK {
			t.Errorf("aud %s: %s", aud, tokens.raw)
		}
	}
}

func TestIdentityAssertionAudienceCanBeConfigured(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t, func(c *oauth.IdentityAssertion) { c.Audience = "urn:acme:mcp" })
	if tokens := f.exchange(jwt.MapClaims{"aud": "urn:acme:mcp"}); tokens.status != http.StatusOK {
		t.Errorf("exchange = %s", tokens.raw)
	}
}

// The request's scope is not signed, so it narrows the assertion's
// scopes, never widens them, and never drops a required one.
func TestIdentityAssertionScopes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, assertionScope, requested, want string
	}{
		{"the assertion's", "read write", "", "read write"},
		{"narrowed", "read write admin", "write", "read write"},
		{"not widened", "read", "read admin", "read"},
		{"none when neither the assertion nor the proxy names any", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newIDJAGFixture(t)
			changes := jwt.MapClaims{"scope": c.assertionScope}
			if c.assertionScope == "" {
				changes["scope"] = nil
				f = newIDJAGFixture(t, func(c *oauth.IdentityAssertion) { c.RequiredScopes = nil })
			}
			var extra []string
			if c.requested != "" {
				extra = []string{"scope", c.requested}
			}
			if tokens := f.exchange(changes, extra...); tokens.Scope != c.want {
				t.Errorf("scope = %q, want %q (%s)", tokens.Scope, c.want, tokens.raw)
			}
		})
	}
}

// A trusted issuer still cannot grant a scope the proxy does not offer.
func TestIdentityAssertionScopesAreLimitedToValidScopes(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixtureWith(t, func(o *oauth.ProxyOptions) { o.ValidScopes = []string{"read", "write"} })
	if tokens := f.exchange(jwt.MapClaims{"scope": "read admin:everything"}); tokens.status != http.StatusOK || tokens.Scope != "read" {
		t.Errorf("exchange = %d %s", tokens.status, tokens.raw)
	}
}

// The proxy's clock decides expiry, as it decides how long the jti is
// kept, so an assertion the proxy's clock says has expired is refused
// even when the real clock says it has not.
func TestIdentityAssertionExpiresOnTheProxyClock(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	claims := f.claims(nil)
	f.clock.advance(90 * time.Second)
	if tokens := f.present(f.clientID, f.enterprise.assertion(t, "oauth-id-jag+jwt", claims)); tokens.Error != "invalid_grant" {
		t.Errorf("exchange = %d %s", tokens.status, tokens.raw)
	}
}

func TestIdentityAssertionReadsScpClaims(t *testing.T) {
	t.Parallel()
	cases := map[string]any{"list": []string{"read", "write"}, "string": "read write"}
	for name, scp := range cases {
		f := newIDJAGFixture(t)
		if tokens := f.exchange(jwt.MapClaims{"scope": nil, "scp": scp}); tokens.Scope != "read write" {
			t.Errorf("%s: scope = %q (%s)", name, tokens.Scope, tokens.raw)
		}
	}
}

func TestIdentityAssertionNeedsAConfidentialClientByDefault(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t, func(c *oauth.IdentityAssertion) { c.PublicClients = false })
	if tokens := f.exchange(nil); tokens.Error != "unauthorized_client" {
		t.Errorf("exchange = %s", tokens.raw)
	}
}

func TestIdentityAssertionUsesTheGivenJWKS(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t, func(c *oauth.IdentityAssertion) {
		c.Algorithms = map[string]string{c.TrustedIssuers[0]: "RS256"}
		c.JWKSURIs = map[string]string{c.TrustedIssuers[0]: c.TrustedIssuers[0] + "/jwks"}
	})
	if tokens := f.exchange(nil); tokens.status != http.StatusOK || f.enterprise.discovery.Load() != 0 {
		t.Errorf("exchange = %s, %d discovery requests", tokens.raw, f.enterprise.discovery.Load())
	}
}

// Discovery runs before the signature is checked, so after it fails the
// issuer is refused for a while without another fetch.
func TestIdentityAssertionBacksOffAfterAFailedDiscovery(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	f.enterprise.broken.Store(true)
	first, second := f.exchange(nil), f.exchange(nil)
	f.enterprise.broken.Store(false)
	f.clock.advance(31 * time.Second)
	third := f.exchange(nil)
	if first.Error != "invalid_grant" || second.Error != "invalid_grant" || third.status != http.StatusOK || f.enterprise.discovery.Load() != 2 {
		t.Errorf("exchanges = %s, %s, %s; %d discovery requests", first.raw, second.raw, third.raw, f.enterprise.discovery.Load())
	}
}

func TestRevokedIdentityTokenIsRefused(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	tokens := f.exchange(nil)
	rec := f.do(http.MethodPost, "/revoke", url.Values{"token": {tokens.AccessToken}, "client_id": {f.clientID}})
	if rec.Code != http.StatusOK || f.verify(tokens.AccessToken) != "refused" {
		t.Errorf("revoke = %d %s; verify = %s", rec.Code, rec.Body.String(), f.verify(tokens.AccessToken))
	}
}

// A proxy that does not accept assertions refuses a token marked as
// issued for one, signed with its key.
func TestIdentityTokenNeedsIdentityAssertion(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	token := forge(t, jwt.MapClaims{
		"iss": "http://localhost:8000/", "aud": "http://localhost:8000/mcp", "client_id": "c", "sub": "mallory",
		"jti": "j", "exp": time.Now().Add(time.Hour).Unix(), "fastmcp_grant": "id_jag",
	})
	if got := f.verify(token); got != "refused" {
		t.Errorf("verify = %s", got)
	}
}

func TestIdentityAssertionIsAdvertised(t *testing.T) {
	t.Parallel()
	f := newIDJAGFixture(t)
	body := f.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil).Body.String()
	if !strings.Contains(body, oauth.GrantJWTBearer) {
		t.Errorf("metadata = %s", body)
	}
}

func TestNewProxyRefusesIdentityAssertionOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		config oauth.IdentityAssertion
		says   string
	}{
		{"no issuers", oauth.IdentityAssertion{}, "TrustedIssuers must not be empty"},
		{"a blank issuer", oauth.IdentityAssertion{TrustedIssuers: []string{" "}}, "must not be blank"},
		{"a shared-secret algorithm", oauth.IdentityAssertion{TrustedIssuers: []string{"https://idp.example"}, Algorithm: "HS256"}, "unsupported identity assertion algorithm"},
		{"an unknown algorithm for one issuer", oauth.IdentityAssertion{TrustedIssuers: []string{"https://idp.example"}, Algorithms: map[string]string{"https://idp.example": "RS999"}}, "RS999"},
		{"a negative lifetime", oauth.IdentityAssertion{TrustedIssuers: []string{"https://idp.example"}, AccessTokenExpiry: -time.Second}, "AccessTokenExpiry"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t)
			opts := proxyOptions(f)
			opts.IdentityAssertion = &c.config
			if _, err := oauth.NewProxy(opts); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("NewProxy = %v, want an error about %s", err, c.says)
			}
		})
	}
}

// A store failure while checking an assertion answers 500, not a refusal.
func TestIdentityAssertionReportsStoreFailures(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, op, collection string }{
		{"recording the jti", "put", "mcp-id-jag-jtis"},
		{"renewing the registration", "put", "mcp-oauth-proxy-clients"},
		{"reading a revocation", "get", "mcp-revoked-id-jag-tokens"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := &armedStore{Memory: store.NewMemory()}
			f := newIDJAGFixtureWith(t, func(o *oauth.ProxyOptions) {
				o.Store = s
				o.ClientRegistrationTTL = time.Hour
			})
			if c.collection == "mcp-revoked-id-jag-tokens" {
				tokens := f.exchange(nil)
				s.arm(c.op, c.collection)
				if _, err := f.proxy.VerifyToken(t.Context(), tokens.AccessToken); err == nil || errors.Is(err, fastmcp.ErrInvalidToken) {
					t.Errorf("VerifyToken = %v, want a store error", err)
				}
				return
			}
			s.arm(c.op, c.collection)
			if tokens := f.exchange(nil); tokens.status != http.StatusInternalServerError {
				t.Errorf("exchange = %d %s", tokens.status, tokens.raw)
			}
		})
	}
}
