package providers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// githubReply is how the fake GitHub API answers one endpoint.
type githubReply struct {
	status int
	header map[string]string
	body   string
}

// fakeGitHub is GitHub's API, answering /user and /user/repos as a test
// says, and counting requests.
type fakeGitHub struct {
	*httptest.Server
	mu       sync.Mutex
	user     githubReply
	repos    githubReply
	requests int
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{
		user:  githubReply{status: http.StatusOK, body: `{"id": 12345, "login": "octocat", "name": "The Octocat", "email": "octocat@example.com", "avatar_url": "https://example.com/a.png"}`},
		repos: githubReply{status: http.StatusOK, header: map[string]string{"X-OAuth-Scopes": "user, repo"}, body: `[]`},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests++
		reply := f.user
		if r.URL.Path == "/user/repos" {
			reply = f.repos
		}
		f.mu.Unlock()
		if r.Header.Get("Authorization") == "" || r.Header.Get("User-Agent") != "FastMCP-GitHub-OAuth" {
			reply = githubReply{status: http.StatusBadRequest}
		}
		for k, v := range reply.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(reply.status)
		_, _ = w.Write([]byte(reply.body))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeGitHub) set(user, repos *githubReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if user != nil {
		f.user = *user
	}
	if repos != nil {
		f.repos = *repos
	}
}

func (f *fakeGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func githubVerifier(f *fakeGitHub, mutate ...func(*providers.GitHubVerifierOptions)) *providers.GitHubTokenVerifier {
	opts := providers.GitHubVerifierOptions{APIURL: f.URL + "/", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	return providers.NewGitHubTokenVerifier(opts)
}

func requireScopes(scopes ...string) func(*providers.GitHubVerifierOptions) {
	return func(o *providers.GitHubVerifierOptions) { o.RequiredScopes = scopes }
}

func TestGitHubTokenVerifierVerdicts(t *testing.T) {
	t.Parallel()
	ok := githubReply{status: http.StatusOK, body: `{"id": 12345}`}
	cases := []struct {
		name     string
		user     githubReply
		repos    *githubReply
		required []string
		want     string
	}{
		{"valid", ok, nil, []string{"user"}, "12345"},
		{"401 is invalid", githubReply{status: 401}, nil, nil, "refused"},
		{"404 is invalid", githubReply{status: 404}, nil, nil, "refused"},
		{"a redirect is not followed", githubReply{status: 302, header: map[string]string{"Location": "https://evil.example/user"}}, nil, nil, "refused"},
		{"string id", githubReply{status: 200, body: `{"id": "u-1"}`}, nil, nil, "u-1"},
		{"plain 403 is invalid", githubReply{status: 403, body: `{"message": "Resource not accessible"}`}, nil, nil, "refused"},
		{"500 is unavailable", githubReply{status: 500}, nil, nil, "error: providers: GitHub token verification unavailable: HTTP 500"},
		{"429 is unavailable", githubReply{status: 429}, nil, nil, "error: providers: GitHub token verification unavailable: HTTP 429"},
		{"403 without quota is unavailable", githubReply{status: 403, header: map[string]string{"X-RateLimit-Remaining": "0"}}, nil, nil, "error: providers: GitHub token verification unavailable: HTTP 403"},
		{"403 with Retry-After is unavailable", githubReply{status: 403, header: map[string]string{"Retry-After": "60"}}, nil, nil, "error: providers: GitHub token verification unavailable: HTTP 403"},
		{"secondary rate limit is unavailable", githubReply{status: 403, body: `{"message": "You have exceeded a Secondary Rate Limit"}`}, nil, nil, "error: providers: GitHub token verification unavailable: HTTP 403"},
		{"malformed user", githubReply{status: 200, body: `not json`}, nil, nil, "error: providers: GitHub token verification unavailable: an invalid user response"},
		{"user without id", githubReply{status: 200, body: `{"login": "octocat"}`}, nil, nil, "error: providers: GitHub token verification unavailable: an invalid user response"},
		{"missing scope", ok, nil, []string{"admin:org"}, "refused"},
		{"app token has user scope", ok, &githubReply{status: 200}, []string{"user"}, "12345"},
		{"scope 401 is invalid", ok, &githubReply{status: 401}, nil, "refused"},
		{"scope 404 is invalid", ok, &githubReply{status: 404}, nil, "refused"},
		{"scope rate limit is unavailable", ok, &githubReply{status: 429}, nil, "error: providers: GitHub token verification unavailable: scopes: HTTP 429"},
		{"scope secondary rate limit", ok, &githubReply{status: 403, body: `{"message": "secondary rate limit"}`}, nil, "error: providers: GitHub token verification unavailable: scopes: HTTP 403"},
		{"scope outage without required scopes", ok, &githubReply{status: 502}, nil, "12345"},
		{"scope outage with required scopes", ok, &githubReply{status: 502}, []string{"user"}, "error: providers: GitHub token verification unavailable: scopes (HTTP 502); required scopes could not be verified"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeGitHub(t)
			f.set(&c.user, c.repos)
			if got := verify(githubVerifier(f, requireScopes(c.required...)), "gho_token"); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestGitHubTokenVerifierTransportFailure(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub(t)
	v := githubVerifier(f, func(o *providers.GitHubVerifierOptions) { o.HTTPClient = refusingClient })
	if got := verify(v, "gho_token"); got != "error: providers: GitHub token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

func TestGitHubTokenVerifierBadAPIURL(t *testing.T) {
	t.Parallel()
	v := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{APIURL: "http://bad host", Logger: quiet})
	if got := verify(v, "gho_token"); got != "error: providers: GitHub token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

func TestGitHubTokenVerifierTruncatedResponse(t *testing.T) {
	t.Parallel()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte(`{"id"`))
	}))
	t.Cleanup(api.Close)
	v := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{APIURL: api.URL, Logger: quiet})
	if got := verify(v, "gho_token"); got != "error: providers: GitHub token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

// onlyTo sends requests only to one origin, and fails the others.
type onlyTo struct{ origin string }

func (o onlyTo) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme+"://"+req.URL.Host != o.origin {
		return nil, errNetworkDown
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestGitHubTokenVerifierScopeTransportFailure(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub(t)
	// /user/repos redirects, and a client that follows redirects fails on
	// the second request.
	f.set(nil, &githubReply{status: http.StatusTemporaryRedirect, header: map[string]string{"Location": "http://elsewhere.invalid/"}})
	client := &http.Client{Transport: onlyTo{f.URL}}
	v := githubVerifier(f, requireScopes("user"), func(o *providers.GitHubVerifierOptions) { o.HTTPClient = client })
	if got := verify(v, "gho_token"); got != "error: providers: GitHub token verification unavailable: scopes (transport error); required scopes could not be verified" {
		t.Errorf("verify = %q", got)
	}
}

func TestGitHubTokenVerifierClaims(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub(t)
	verified, err := githubVerifier(f).VerifyToken(t.Context(), "gho_token")
	if err != nil {
		t.Fatal(err)
	}
	if verified.ClientID != "12345" || strings.Join(verified.Scopes, " ") != "user repo" || !verified.ExpiresAt.IsZero() {
		t.Errorf("verified = %+v", verified)
	}
	if verified.Claims["login"] != "octocat" || verified.Claims["email"] != "octocat@example.com" || verified.Claims["sub"] != "12345" {
		t.Errorf("claims = %v", verified.Claims)
	}
}

func TestGitHubTokenVerifierCaches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		ttl   time.Duration
		repos githubReply
		want  int
	}{
		{"off by default", 0, githubReply{status: 200}, 4},
		{"on with a TTL", time.Minute, githubReply{status: 200}, 2},
		{"not when the scopes were unavailable", time.Minute, githubReply{status: 503}, 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeGitHub(t)
			f.set(nil, &c.repos)
			v := githubVerifier(f, func(o *providers.GitHubVerifierOptions) { o.CacheTTL = c.ttl })
			first, _ := v.VerifyToken(t.Context(), "gho_token")
			first.Scopes = append(first.Scopes, "changed")
			first.Claims["login"] = "changed"
			second, err := v.VerifyToken(t.Context(), "gho_token")
			if err != nil || f.count() != c.want || second.Claims["login"] == "changed" || len(second.Scopes) == len(first.Scopes) {
				t.Errorf("requests = %d, want %d; second = %+v, %v", f.count(), c.want, second, err)
			}
		})
	}
}

func TestGitHubTokenVerifierDoesNotCacheFailures(t *testing.T) {
	t.Parallel()
	f := newFakeGitHub(t)
	v := githubVerifier(f, func(o *providers.GitHubVerifierOptions) { o.CacheTTL = time.Minute })
	f.set(&githubReply{status: 401}, nil)
	_ = verify(v, "gho_token")
	f.set(&githubReply{status: 200, body: `{"id": 7}`}, nil)
	if got := verify(v, "gho_token"); got != "7" {
		t.Errorf("verify after a failure = %q", got)
	}
}

func TestNewGitHubDefaults(t *testing.T) {
	t.Parallel()
	proxy, err := providers.NewGitHub(providers.GitHubOptions{Proxy: proxyOptions()})
	if err != nil {
		t.Fatal(err)
	}
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != "https://github.com/login/oauth/authorize" {
		t.Errorf("upstream = %s", got)
	}
	if got := proxy.RequiredScopes(); len(got) != 1 || got[0] != "user" {
		t.Errorf("RequiredScopes = %v", got)
	}
	metadata := s.getJSON("/.well-known/oauth-authorization-server")
	if metadata["issuer"] != "http://localhost:8000/" {
		t.Errorf("issuer = %v", metadata["issuer"])
	}
}

func TestNewGitHubNeedsAClientID(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.UpstreamClientID = ""
	if _, err := providers.NewGitHub(providers.GitHubOptions{Proxy: opts}); err == nil || !strings.Contains(err.Error(), "UpstreamClientID") {
		t.Errorf("err = %v", err)
	}
}

func TestNewGitHubKeepsTheProxySecureDefaults(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.AllowedClientRedirectURIs = nil
	_, err := providers.NewGitHub(providers.GitHubOptions{Proxy: opts})
	if err == nil {
		t.Error("NewGitHub took ConsentExternal without redirect patterns")
	}
}

func TestGitHubLogin(t *testing.T) {
	t.Parallel()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	api := newFakeGitHub(t)
	opts := proxyOptions()
	opts.UpstreamAuthorizationEndpoint = idp.AuthorizeURL()
	opts.UpstreamTokenEndpoint = idp.TokenURL()
	proxy, err := providers.NewGitHub(providers.GitHubOptions{
		Proxy:          opts,
		RequiredScopes: []string{"repo"},
		Verifier:       providers.GitHubVerifierOptions{APIURL: api.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens := newRouteServer(t, proxy).login(nil)
	if got := verify(proxy, tokens.AccessToken); got != "12345" {
		t.Errorf("verify = %q (%s)", got, tokens.raw)
	}
	api.set(nil, &githubReply{status: 200, header: map[string]string{"X-OAuth-Scopes": "user"}})
	if got := verify(proxy, tokens.AccessToken); got != "refused" {
		t.Errorf("verify without repo = %q", got)
	}
	api.set(nil, &githubReply{status: 503})
	if got := verify(proxy, tokens.AccessToken); !strings.HasPrefix(got, "error: ") {
		t.Errorf("verify during an outage = %q", got)
	}
	var _ fastmcp.AuthProvider = proxy
}
