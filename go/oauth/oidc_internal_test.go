package oauth

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// countingDocumentServer serves a valid discovery document for an issuer
// at every path, and counts the requests for each issuer path.
type countingDocumentServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests map[string]int
}

func newCountingDocumentServer(t *testing.T) *countingDocumentServer {
	t.Helper()
	s := &countingDocumentServer{requests: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuerPath := strings.TrimSuffix(r.URL.Path, discoveryPath)
		s.mu.Lock()
		s.requests[issuerPath]++
		s.mu.Unlock()
		//nolint:gosec // G705: a JSON test document, with the test server's own host
		_, _ = w.Write([]byte(`{
			"issuer": "http://` + r.Host + issuerPath + `",
			"authorization_endpoint": "https://example.com/authorize",
			"token_endpoint": "https://example.com/token",
			"jwks_uri": "https://example.com/jwks",
			"response_types_supported": ["code"],
			"subject_types_supported": ["public"],
			"id_token_signing_alg_values_supported": ["RS256"]
		}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *countingDocumentServer) requestsFor(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[path]
}

func TestOIDCCacheEvictsTheLeastRecentlyUsedDocument(t *testing.T) {
	t.Parallel()
	// A cache of its own, since the process's cache is shared with the
	// other tests, which a full cache would evict from.
	cache := &oidcCache{}
	srv := newCountingDocumentServer(t)
	fetch := func(path string) {
		t.Helper()
		if _, err := cache.fetch(t.Context(), srv.URL+path+discoveryPath, DiscoveryOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range oidcCacheMaxSize {
		fetch("/" + strconv.Itoa(i))
	}
	// Using /0 again leaves /1 the least recently used, which the next
	// document evicts.
	fetch("/0")
	fetch("/new")
	fetch("/0")
	fetch("/1")
	tests := []struct {
		path string
		want int
	}{
		{"/0", 1},
		{"/1", 2},
		{"/2", 1},
		{"/new", 1},
	}
	for _, tt := range tests {
		if got := srv.requestsFor(tt.path); got != tt.want {
			t.Errorf("requests for %s = %d, want %d", tt.path, got, tt.want)
		}
	}
	if got := len(cache.entries); got != oidcCacheMaxSize {
		t.Errorf("entries = %d, want %d", got, oidcCacheMaxSize)
	}
}

func TestCheckIssuer(t *testing.T) {
	t.Parallel()
	const azure = "https://login.microsoftonline.com"
	cases := []struct {
		name, configURL, issuer string
		accepted                bool
	}{
		{"OpenID Connect discovery", "https://idp.example/.well-known/openid-configuration", "https://idp.example", true},
		{"issuer with a trailing slash", "https://idp.example/.well-known/openid-configuration", "https://idp.example/", true},
		{"issuer with a path", "https://idp.example/tenant/.well-known/openid-configuration", "https://idp.example/tenant", true},
		{"a query on the URL", "https://idp.example/.well-known/openid-configuration?x=1", "https://idp.example", true},
		{"RFC 8414 metadata", "https://idp.example/.well-known/oauth-authorization-server", "https://idp.example", true},
		{"RFC 8414 metadata for an issuer with a path", "https://idp.example/.well-known/oauth-authorization-server/tenant", "https://idp.example/tenant", true},
		{"RFC 8414 form of OpenID Connect discovery", "https://idp.example/.well-known/openid-configuration/tenant", "https://idp.example/tenant", true},
		{"OpenID Connect discovery appended to an RFC 8414 issuer", "https://idp.example/tenant/.well-known/oauth-authorization-server", "https://idp.example/tenant", true},
		{"Azure multi-tenant", azure + "/common/v2.0/.well-known/openid-configuration", azure + "/{tenantid}/v2.0", true},
		{"Azure organizations", azure + "/organizations/v2.0/.well-known/openid-configuration", azure + "/{tenantid}/v2.0", true},
		{"Azure single tenant", azure + "/7f9c/v2.0/.well-known/openid-configuration", azure + "/7f9c/v2.0", true},
		{"another host", "https://idp.example/.well-known/openid-configuration", "https://accounts.example", false},
		{"another path", "https://idp.example/a/.well-known/openid-configuration", "https://idp.example/b", false},
		{"a path the URL lacks", "https://idp.example/.well-known/openid-configuration", "https://idp.example/tenant", false},
		{"a template for a segment the URL lacks", azure + "/v2.0/.well-known/openid-configuration", azure + "/{tenantid}/v2.0", false},
		{"a template in the host", "https://idp.example/.well-known/openid-configuration", "https://{tenant}.example", false},
		{"a template for an empty segment", azure + "//v2.0/.well-known/openid-configuration", azure + "/{tenantid}/v2.0", false},
		{"no well-known path", "https://idp.example/config.json", "https://idp.example", false},
		{"not an issuer URL", "https://idp.example/.well-known/openid-configuration", "idp.example", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if err := checkIssuer(c.configURL, c.issuer); (err == nil) != c.accepted {
				t.Errorf("checkIssuer = %v, want accepted %v", err, c.accepted)
			}
		})
	}
}
