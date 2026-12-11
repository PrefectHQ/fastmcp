package providers_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// descopeProject is the project in testdata/descope.json.
const descopeProject = "P2abc123"

// descopeAPI stands in for api.descope.com: it serves the recorded
// discovery document, with its URLs moved to the server, under every path
// Descope serves it, and the project's JWKS from an authtest.IDP.
type descopeAPI struct {
	*httptest.Server
	idp *authtest.IDP

	mu       sync.Mutex
	doc      string
	status   int
	requests int
}

func newDescopeAPI(t *testing.T) *descopeAPI {
	t.Helper()
	data, err := os.ReadFile("testdata/descope.json")
	if err != nil {
		t.Fatal(err)
	}
	d := &descopeAPI{idp: authtest.New(), status: http.StatusOK}
	t.Cleanup(d.idp.Close)
	idpURL, _ := url.Parse(d.idp.URL)
	jwks := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(idpURL)
		pr.Out.URL.Path = "/jwks"
	}}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/"+descopeProject+"/.well-known/jwks.json":
			jwks.ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"), strings.HasSuffix(r.URL.Path, "/.well-known/oauth-authorization-server"):
			d.mu.Lock()
			d.requests++
			status, doc := d.status, d.doc
			d.mu.Unlock()
			w.WriteHeader(status)
			_, _ = w.Write([]byte(doc))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(d.Close)
	d.doc = strings.ReplaceAll(string(data), "https://api.descope.com", d.URL)
	return d
}

// answer makes the documents answer status and doc from now on.
func (d *descopeAPI) answer(status int, doc string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status, d.doc = status, doc
}

func (d *descopeAPI) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.requests
}

// projectConfigURL is the project's discovery document, and
// serverConfigURL an MCP server's.
func (d *descopeAPI) projectConfigURL() string {
	return d.URL + "/v1/apps/" + descopeProject + "/.well-known/openid-configuration"
}

func (d *descopeAPI) serverConfigURL() string {
	return d.URL + "/v1/apps/agentic/" + descopeProject + "/M123/.well-known/openid-configuration"
}

// token returns a project token naming issuer, a path below the API.
func (d *descopeAPI) token(issuer string) string {
	return d.idp.Token(map[string]any{"iss": d.URL + issuer, "aud": descopeProject, "sub": "alice", "exp": 4102444800})
}

func descopeProvider(t *testing.T, opts providers.DescopeOptions) *providers.Descope {
	t.Helper()
	opts.BaseURL, opts.Logger = "http://localhost:8000/", quiet
	provider, err := providers.NewDescope(opts)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestDescopeAcceptsEveryIssuerOfTheProject(t *testing.T) {
	t.Parallel()
	issuers := []struct {
		issuer string
		want   string
	}{
		{"/v1/apps/P2abc123", "alice"},
		{"/v1/apps/agentic/P2abc123/M123", "alice"},
		{"/v1/apps/P2abc123/T2tenant456", "alice"},
		{"/v1/apps/P2abc123/T2tenant456/", "alice"},
		{"/v1/apps/agentic/P2other456/M123", "refused"},
		{"/v1/apps/agentic/P2abc123/M123/extra", "refused"},
		{"/v1/apps/agentic/P2abc123", "refused"},
		{"/v1/apps/P2other456/T2tenant789", "refused"},
		{"/v1/apps/P2abc123456", "refused"},
		{"/v1/apps/P2other456", "refused"},
		{"/v1/apps/P2abc123//", "refused"},
	}
	configs := []struct {
		name string
		opts func(*descopeAPI) providers.DescopeOptions
	}{
		{"project config", func(d *descopeAPI) providers.DescopeOptions {
			return providers.DescopeOptions{ConfigURL: d.projectConfigURL()}
		}},
		{"MCP server config", func(d *descopeAPI) providers.DescopeOptions {
			return providers.DescopeOptions{ConfigURL: d.serverConfigURL()}
		}},
		{"project ID", func(d *descopeAPI) providers.DescopeOptions {
			return providers.DescopeOptions{ProjectID: descopeProject, DescopeBaseURL: d.URL + "/"}
		}},
	}
	for _, config := range configs {
		for _, c := range issuers {
			t.Run(config.name+c.issuer, func(t *testing.T) {
				t.Parallel()
				d := newDescopeAPI(t)
				provider := descopeProvider(t, config.opts(d))
				if got := verify(provider, d.token(c.issuer)); got != c.want {
					t.Errorf("verify = %q, want %q", got, c.want)
				}
			})
		}
	}
}

func TestDescopeRefusesAnotherAudienceAndHost(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	provider := descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL()})
	cases := map[string]map[string]any{
		"other audience": {"iss": d.URL + "/v1/apps/P2abc123", "aud": "P2other", "sub": "alice"},
		"other host":     {"iss": "https://evil.example.com/v1/apps/P2abc123", "aud": descopeProject, "sub": "alice"},
		"no issuer":      {"aud": descopeProject, "sub": "alice"},
	}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := verify(provider, d.idp.Token(claims)); got != "refused" {
				t.Errorf("verify = %q", got)
			}
		})
	}
}

func TestDescopeAdvertisesTheConfiguredServer(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	cases := []struct {
		name string
		opts providers.DescopeOptions
		want string
	}{
		{"project config", providers.DescopeOptions{ConfigURL: d.projectConfigURL()}, d.URL + "/v1/apps/P2abc123"},
		{"MCP server config", providers.DescopeOptions{ConfigURL: d.serverConfigURL()}, d.URL + "/v1/apps/agentic/P2abc123/M123"},
		{"config URL without the well-known path", providers.DescopeOptions{ConfigURL: d.URL + "/v1/apps/P2abc123/"}, d.URL + "/v1/apps/P2abc123"},
		{"config URL wins over a project ID", providers.DescopeOptions{ConfigURL: d.projectConfigURL(), ProjectID: "P2old", DescopeBaseURL: "https://old.example.com"}, d.URL + "/v1/apps/P2abc123"},
		{"base URL without a scheme", providers.DescopeOptions{ProjectID: descopeProject, DescopeBaseURL: "api.descope.com"}, "https://api.descope.com/v1/apps/P2abc123"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.ScopesSupported = []string{}
			metadata := newRouteServer(t, descopeProvider(t, c.opts)).getJSON("/.well-known/oauth-protected-resource/mcp")
			if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{c.want}) {
				t.Errorf("authorization_servers = %v, want %s", got, c.want)
			}
		})
	}
}

func TestDescopeRefusesBadOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts providers.DescopeOptions
		want string
	}{
		{"nothing", providers.DescopeOptions{}, "ConfigURL"},
		{"project ID alone", providers.DescopeOptions{ProjectID: descopeProject}, "ConfigURL"},
		{"no project in the URL", providers.DescopeOptions{ConfigURL: "https://api.descope.com/v1/.well-known/openid-configuration"}, "project ID"},
		{"apps without a project", providers.DescopeOptions{ConfigURL: "https://api.descope.com/v1/apps"}, "project ID"},
		{"agentic without a project", providers.DescopeOptions{ConfigURL: "https://api.descope.com/v1/apps/agentic/"}, "project ID"},
		{"URL that does not parse", providers.DescopeOptions{ConfigURL: "https://[::1/v1/apps/P2abc123"}, "does not parse"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.BaseURL = "http://localhost:8000"
			if _, err := providers.NewDescope(c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
	if _, err := providers.NewDescope(providers.DescopeOptions{ConfigURL: "https://api.descope.com/v1/apps/P2abc123"}); err == nil {
		t.Error("NewDescope took no BaseURL")
	}
}

func TestDescopeDiscoversScopesLazily(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	provider := descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL()})
	s := newRouteServer(t, provider)
	if d.count() != 0 {
		t.Fatalf("building the provider and its routes made %d requests", d.count())
	}
	for range 2 {
		rec := s.do(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
		if !strings.Contains(rec.Body.String(), `"scopes_supported":["openid","profile","email","phone","descope.claims","descope.custom_claims"]`) || rec.Header().Get("Cache-Control") != "public, max-age=3600" {
			t.Errorf("metadata = %s %v", rec.Body.String(), rec.Header())
		}
	}
	if d.count() != 1 {
		t.Errorf("discovery requests = %d, want 1", d.count())
	}
}

func TestDescopeScopeDiscoveryFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		doc    string
		want   string
		cache  string
	}{
		{"server error", 500, `{}`, `"bearer_methods_supported"`, "no-store"},
		{"not JSON", 200, `nope`, `"bearer_methods_supported"`, "no-store"},
		{"no scopes", 200, `{}`, `"bearer_methods_supported"`, "no-store"},
		{"scopes not a list", 200, `{"scopes_supported": "openid"}`, `"bearer_methods_supported"`, "no-store"},
		{"scopes not strings", 200, `{"scopes_supported": [1, 2]}`, `"bearer_methods_supported"`, "no-store"},
		{"empty scopes", 200, `{"scopes_supported": []}`, `"scopes_supported":[]`, "public, max-age=3600"},
		{"some strings", 200, `{"scopes_supported": ["openid", 7]}`, `"scopes_supported":["openid"]`, "public, max-age=3600"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDescopeAPI(t)
			d.answer(c.status, c.doc)
			s := newRouteServer(t, descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL()}))
			rec := s.do(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.want) || rec.Header().Get("Cache-Control") != c.cache {
				t.Errorf("metadata = %d %s %v", rec.Code, rec.Body.String(), rec.Header())
			}
			if c.cache == "no-store" && strings.Contains(rec.Body.String(), "scopes_supported") {
				t.Errorf("metadata advertises scopes it could not discover: %s", rec.Body.String())
			}
		})
	}
}

func TestDescopeDoesNotRetryFailedScopeDiscoveryAtOnce(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	good := d.doc
	d.answer(http.StatusServiceUnavailable, `{}`)
	s := newRouteServer(t, descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL()}))
	_ = s.do(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
	d.answer(http.StatusOK, good)
	rec := s.do(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
	if strings.Contains(rec.Body.String(), `"openid"`) || rec.Header().Get("Cache-Control") != "no-store" || d.count() != 1 {
		t.Errorf("metadata right after a failure = %s, requests = %d", rec.Body.String(), d.count())
	}
}

func TestDescopeScopeDiscoveryTransportFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts providers.DescopeOptions
	}{
		{"unreachable", providers.DescopeOptions{ProjectID: descopeProject, DescopeBaseURL: "https://api.descope.example", HTTPClient: refusingClient}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := newRouteServer(t, descopeProvider(t, c.opts)).do(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("metadata = %d %v", rec.Code, rec.Header())
			}
		})
	}
}

func TestDescopeOtherMethodsDoNotDiscover(t *testing.T) {
	t.Parallel()
	cases := []struct {
		method string
		status int
	}{
		{http.MethodOptions, http.StatusOK},
		{http.MethodPost, http.StatusMethodNotAllowed},
	}
	for _, c := range cases {
		t.Run(c.method, func(t *testing.T) {
			t.Parallel()
			d := newDescopeAPI(t)
			s := newRouteServer(t, descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL()}))
			rec := s.do(c.method, "/.well-known/oauth-protected-resource/mcp", nil)
			if rec.Code != c.status || rec.Header().Get("Cache-Control") != "no-store" || d.count() != 0 {
				t.Errorf("%s = %d %v, requests = %d", c.method, rec.Code, rec.Header(), d.count())
			}
		})
	}
}

func TestDescopeExplicitScopesSkipDiscovery(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: "secret", Algorithm: "HS256", RequiredScopes: []string{"custom"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		opts     providers.DescopeOptions
		required []string
		want     []string
	}{
		{"required", providers.DescopeOptions{RequiredScopes: []string{"read"}}, []string{"read"}, []string{"read"}},
		{"supported", providers.DescopeOptions{ScopesSupported: []string{"openid"}}, nil, []string{"openid"}},
		{"both differ", providers.DescopeOptions{RequiredScopes: []string{"read"}, ScopesSupported: []string{"openid", "read"}}, []string{"read"}, []string{"openid", "read"}},
		{"custom verifier", providers.DescopeOptions{TokenVerifier: custom}, []string{"custom"}, []string{"custom"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.ConfigURL = d.projectConfigURL()
			provider := descopeProvider(t, c.opts)
			metadata := newRouteServer(t, provider).getJSON("/.well-known/oauth-protected-resource/mcp")
			if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, c.want) || !slices.Equal(provider.RequiredScopes(), c.required) {
				t.Errorf("scopes_supported = %v, required = %v", got, provider.RequiredScopes())
			}
		})
	}
	if d.count() != 0 {
		t.Errorf("discovery requests = %d, want 0", d.count())
	}
}

func TestDescopeRequiredScopes(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	provider := descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL(), RequiredScopes: []string{"read"}})
	cases := map[string]string{"read write": "alice", "write": "refused"}
	for scope, want := range cases {
		token := d.idp.Token(map[string]any{"iss": d.URL + "/v1/apps/P2abc123", "aud": descopeProject, "sub": "alice", "scope": scope})
		if got := verify(provider, token); got != want {
			t.Errorf("verify with %q = %q, want %q", scope, got, want)
		}
	}
}

func TestDescopeForwardsMetadata(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		config   func(*descopeAPI) string
		requests int
	}{
		{"project config fetches one URL", (*descopeAPI).projectConfigURL, 1},
		{"MCP server config falls back to the project", (*descopeAPI).serverConfigURL, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := newDescopeAPI(t)
			d.answer(http.StatusInternalServerError, `{}`)
			s := newRouteServer(t, descopeProvider(t, providers.DescopeOptions{ConfigURL: c.config(d), ScopesSupported: []string{}}))
			rec := s.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
			if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "Descope") || d.count() != c.requests {
				t.Errorf("forwarded = %d %s, requests = %d, want %d", rec.Code, rec.Body.String(), d.count(), c.requests)
			}
		})
	}
}

func TestDescopeRoutesForABadPath(t *testing.T) {
	t.Parallel()
	d := newDescopeAPI(t)
	provider := descopeProvider(t, providers.DescopeOptions{ConfigURL: d.projectConfigURL()})
	if routes := provider.Routes("/%zz"); len(routes) != 0 {
		t.Errorf("routes = %v", routes)
	}
}
