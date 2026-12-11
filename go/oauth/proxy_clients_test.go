package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func TestProxyRegistersPublicClients(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.ValidScopes = []string{"read", "write"} })
	rec := f.do(http.MethodPost, "/register", `{"redirect_uris": ["`+testRedirect+`"], "token_endpoint_auth_method": "client_secret_post"}`)
	var client map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &client); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	if client["token_endpoint_auth_method"] != "none" || client["client_secret"] != nil || client["scope"] != "read write" || client["application_type"] != "native" {
		t.Errorf("client = %v, want a public native client with the proxy's scopes", client)
	}
}

func TestProxyRefusesRegistrations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		metadata string
		says     string
	}{
		{"redirect outside the patterns", `{"redirect_uris": ["https://evil.example/cb"]}`, "is not allowed."},
		{"loopback for a web client", `{"redirect_uris": ["http://localhost:3000/cb"], "application_type": "web"}`, "application_type 'web'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
				o.AllowedClientRedirectURIs = []string{"http://localhost:*", "https://app.example/*"}
			})
			rec := f.do(http.MethodPost, "/register", c.metadata)
			code, description := errorOf(t, rec)
			if code != "invalid_redirect_uri" || !strings.Contains(description, c.says) {
				t.Errorf("register = %s %s, want invalid_redirect_uri saying %q", code, description, c.says)
			}
		})
	}
}

// proxyAuthorizeTo is clientID's authorization request with redirect as
// its redirect URI, or none.
func proxyAuthorizeTo(clientID, redirect string) string {
	q := url.Values{
		"response_type":  {"code"},
		"client_id":      {clientID},
		"code_challenge": {challengeOf(testVerifier)},
	}
	if redirect != "" {
		q.Set("redirect_uri", redirect)
	}
	return "/authorize?" + q.Encode()
}

func TestProxyChecksRedirectURIs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		patterns   []string
		registered string
		requested  string
		allowed    bool
	}{
		{"registered", nil, `["http://localhost:3000/callback"]`, testRedirect, true},
		{"loopback on another port", nil, `["http://localhost:3000/callback"]`, "http://localhost:4000/callback", true},
		{"not registered", nil, `["http://localhost:3000/callback"]`, "https://app.example/cb", false},
		{"unsafe scheme", nil, `["http://localhost:3000/callback"]`, "javascript:alert(1)", false},
		{"matches a pattern", []string{"https://app.example/*"}, `["https://app.example/cb"]`, "https://app.example/other", true},
		{"outside the patterns", []string{"https://app.example/*"}, `["https://app.example/cb"]`, "https://evil.example/cb", false},
		{"two registered, unnamed", nil, `["http://localhost:3000/a", "http://localhost:3000/b"]`, "", false},
		{"loopback for a web client", nil, `["https://app.example/cb"], "application_type": "web"`, "http://localhost:3000/cb", false},
		{"unknown client", nil, `["http://localhost:3000/callback"]`, "unknown", false},
		{"only one registered", nil, `["http://localhost:3000/callback"]`, "", true},
		{"only one registered, outside the patterns", []string{"https://app.example/*"}, `["https://app.example/cb"]`, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.AllowedClientRedirectURIs = c.patterns })
			clientID := f.register(`{"redirect_uris": ` + c.registered + `}`)
			if c.requested == "unknown" {
				clientID, c.requested = "unknown", testRedirect
			}
			rec := f.do(http.MethodGet, proxyAuthorizeTo(clientID, c.requested), nil)
			allowed := rec.Code == http.StatusFound && strings.HasPrefix(rec.Header().Get("Location"), f.idp.URL)
			if allowed != c.allowed {
				t.Errorf("authorize = %d %s %s, want allowed %v", rec.Code, rec.Header().Get("Location"), rec.Body.String(), c.allowed)
			}
		})
	}
}

func TestProxyChecksTheResolvedRedirectAgainstNewPatterns(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	clientID := f.register(`{"redirect_uris": ["https://app.example/cb"], "application_type": "web"}`)
	strict := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Store = f.store
		o.AllowedClientRedirectURIs = []string{"https://other.example/*"}
	})
	rec := strict.do(http.MethodGet, proxyAuthorizeTo(clientID, ""), nil)
	if rec.Code == http.StatusFound && strings.HasPrefix(rec.Header().Get("Location"), strict.idp.URL) {
		t.Errorf("authorize = %d %s, want a refusal", rec.Code, rec.Header().Get("Location"))
	}
}

func TestProxyAcceptsTheUpstreamClientIDAsAClient(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	rec := f.do(http.MethodGet, proxyAuthorizeTo("upstream-client", "http://localhost:9999/cb"), nil)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), f.idp.URL) {
		t.Errorf("authorize = %d %s", rec.Code, rec.Body.String())
	}
}

// ttlStore records the time to live of each write to a collection.
type ttlStore struct {
	*store.Memory
	mu   sync.Mutex
	ttls map[string][]time.Duration
}

func (s *ttlStore) Put(ctx context.Context, collection, key string, value json.RawMessage, ttl time.Duration) error {
	s.mu.Lock()
	s.ttls[collection] = append(s.ttls[collection], ttl)
	s.mu.Unlock()
	return s.Memory.Put(ctx, collection, key, value, ttl)
}

func TestProxyRenewsRegistrationsThatAreUsed(t *testing.T) {
	t.Parallel()
	s := &ttlStore{Memory: store.NewMemory(), ttls: map[string][]time.Duration{}}
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) {
		o.Store = s
		o.ClientRegistrationTTL = time.Hour
	})
	clientID, tokens := f.login()
	f.refresh(clientID, tokens.RefreshToken)
	got := s.ttls["mcp-oauth-proxy-clients"]
	if len(got) != 3 || got[0] != time.Hour || got[2] != time.Hour {
		t.Errorf("client writes = %v, want registration, code exchange, and refresh, each for an hour", got)
	}
}

func TestProxyKeepsRegistrationsWithoutATTL(t *testing.T) {
	t.Parallel()
	s := &ttlStore{Memory: store.NewMemory(), ttls: map[string][]time.Duration{}}
	f := newProxyFixture(t, func(o *oauth.ProxyOptions) { o.Store = s })
	f.login()
	if got := s.ttls["mcp-oauth-proxy-clients"]; len(got) != 1 || got[0] != store.NoExpiry {
		t.Errorf("client writes = %v, want one that does not expire", got)
	}
}

func TestProxyAdvertisesPublicClientsAndCIMD(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(*oauth.ProxyOptions)
		methods string
	}{
		{"default", func(*oauth.ProxyOptions) {}, `["none","private_key_jwt"]`},
		{"without CIMD", func(o *oauth.ProxyOptions) { o.DisableCIMD = true }, `["none"]`},
		{"own CIMD manager", func(o *oauth.ProxyOptions) { o.CIMD = oauth.NewCIMDManager(oauth.CIMDOptions{}) }, `["none","private_key_jwt"]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newProxyFixture(t, c.mutate)
			rec := f.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
			var metadata struct {
				Methods json.RawMessage `json:"token_endpoint_auth_methods_supported"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &metadata); err != nil || string(metadata.Methods) != c.methods {
				t.Errorf("metadata = %s, want methods %s", rec.Body.String(), c.methods)
			}
		})
	}
}
