package fastmcp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// tokenTable is an auth provider that verifies the tokens it holds.
type tokenTable struct {
	fastmcp.BaseAuthProvider
	tokens map[string]*fastmcp.VerifiedToken
	// err, when set, is what every verification returns.
	err    error
	routes []fastmcp.AuthRoute
}

func (p *tokenTable) VerifyToken(_ context.Context, token string) (*fastmcp.VerifiedToken, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.tokens[token], nil
}

func (p *tokenTable) Routes(string) []fastmcp.AuthRoute { return p.routes }

// metadataRoute is a route at the metadata path of
// https://api.example.com/mcp that answers "metadata".
var metadataRoute = fastmcp.AuthRoute{
	Path: "/.well-known/oauth-protected-resource/mcp",
	Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "metadata")
	}),
}

// notesTokens is a provider for https://api.example.com that requires
// notes:read and serves the metadata route.
func notesTokens() *tokenTable {
	return &tokenTable{
		BaseAuthProvider: fastmcp.BaseAuthProvider{BaseURL: "https://api.example.com", Scopes: []string{"notes:read"}},
		tokens: map[string]*fastmcp.VerifiedToken{
			"good":   {ClientID: "client-1", Scopes: []string{"notes:read"}, Subject: "user-1"},
			"narrow": {ClientID: "client-1", Scopes: []string{"other"}},
			"stale":  {ClientID: "client-1", Scopes: []string{"notes:read"}, ExpiresAt: time.Unix(946684800, 0)},
		},
		routes: []fastmcp.AuthRoute{metadataRoute},
	}
}

// connectWithToken connects a raw SDK client that sends token to url.
func connectWithToken(t *testing.T, url, token string) (*mcp.ClientSession, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: url, MaxRetries: -1, HTTPClient: &http.Client{Transport: withToken{token, ownTransport(t)}},
	}
	cs, err := c.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err == nil {
		t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

// whoamiServer is a server with a tool that reports the request's token.
func whoamiServer() *fastmcp.Server {
	s := fastmcp.New("notes", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		token, ok := fastmcp.AccessToken(ctx)
		if !ok {
			return "nobody", nil
		}
		return token.ClientID + " as " + token.Subject, nil
	})
	return s
}

func TestAToolReadsTheVerifiedToken(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(notesTokens())))
	t.Cleanup(srv.Close)
	cs, err := connectWithToken(t, srv.URL, "good")
	if err != nil {
		t.Fatal(err)
	}

	res := callTool(t, cs, "whoami", map[string]any{})

	if text, _ := res.Content[0].(*mcp.TextContent); text.Text != "client-1 as user-1" {
		t.Fatalf("got %+v", res.Content)
	}
}

func TestAToolSeesNoTokenWithoutAuth(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(whoamiServer().Handler())
	t.Cleanup(srv.Close)
	cs := connectHTTP(t, srv.URL)

	res := callTool(t, cs, "whoami", map[string]any{})

	if text, _ := res.Content[0].(*mcp.TextContent); text.Text != "nobody" {
		t.Fatalf("got %+v", res.Content)
	}
}

// reply is an HTTP response with its body read.
type reply struct {
	StatusCode int
	Header     http.Header
	body       string
}

// withToken is an HTTP transport that sends a bearer token with each
// request through base.
type withToken struct {
	token string
	base  http.RoundTripper
}

func (w withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+w.token)
	return w.base.RoundTrip(r)
}

// send sends req and returns the response with its body read.
func send(t *testing.T, req *http.Request) reply {
	t.Helper()
	resp, err := (&http.Client{Transport: ownTransport(t)}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header, string(body)}
}

// postWith sends an empty POST with an Authorization header, or none when
// authorization is empty.
func postWith(t *testing.T, url, authorization string) (reply, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	r := send(t, req)
	return r, r.body
}

const notesChallenge = `scope="notes:read", resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"`

func TestBearerAuthRefusesRequests(t *testing.T) {
	t.Parallel()
	invalid := `{"error": "invalid_token", "error_description": "Authentication failed. The provided bearer token is invalid, ` +
		`expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. ` +
		`Your client should automatically re-register and obtain new tokens."}`
	cases := []struct {
		name, authorization string
		status              int
		challenge, body     string
	}{
		{"no token", "", 401, "Bearer " + notesChallenge, ""},
		{"another scheme", "Basic dXNlcjpwYXNz", 401, "Bearer " + notesChallenge, ""},
		{"unknown token", "Bearer nope", 401, `Bearer error="invalid_token", error_description="Authentication failed.`, invalid},
		{"expired token", "Bearer stale", 401, `Bearer error="invalid_token"`, invalid},
		{
			"missing scope", "Bearer narrow", 403,
			`Bearer error="insufficient_scope", error_description="Required scope: notes:read", ` + notesChallenge,
			`{"error": "insufficient_scope", "error_description": "Required scope: notes:read"}`,
		},
	}
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(notesTokens())))
	t.Cleanup(srv.Close)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resp, body := postWith(t, srv.URL, c.authorization)

			if resp.StatusCode != c.status || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), c.challenge) || body != c.body {
				t.Fatalf("got %d %q %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), body)
			}
		})
	}
}

func TestBearerAuthAnswers500WhenTheProviderCannotTell(t *testing.T) {
	t.Parallel()
	provider := &tokenTable{err: errors.New("the introspection endpoint is down")}
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(provider)))
	t.Cleanup(srv.Close)

	resp, body := postWith(t, srv.URL, "Bearer good")

	if resp.StatusCode != http.StatusInternalServerError || body != "Internal Server Error" {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
}

func TestBearerAuthRefusesWhatTheProviderCallsInvalid(t *testing.T) {
	t.Parallel()
	provider := &tokenTable{err: errors.Join(errors.New("signature mismatch"), fastmcp.ErrInvalidToken)}
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(provider)))
	t.Cleanup(srv.Close)

	resp, _ := postWith(t, srv.URL, "Bearer good")

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestBearerAuthReadsTheFirstAuthorizationHeader(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(notesTokens())))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header["Authorization"] = []string{"Basic dXNlcjpwYXNz", "Bearer good"}

	resp := send(t, req)

	if !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), `Bearer error="invalid_token"`) {
		t.Fatalf("got %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

func TestTheChallengeOmitsMetadataThatNoRouteServes(t *testing.T) {
	t.Parallel()
	provider := notesTokens()
	provider.routes = nil
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(provider)))
	t.Cleanup(srv.Close)

	resp, _ := postWith(t, srv.URL, "")

	if got := resp.Header.Get("WWW-Authenticate"); got != `Bearer scope="notes:read"` {
		t.Fatalf("got %q", got)
	}
}

func TestTheChallengeNamesTheMetadataOfTheMCPPath(t *testing.T) {
	t.Parallel()
	provider := notesTokens()
	provider.routes = []fastmcp.AuthRoute{{Path: "/.well-known/oauth-protected-resource/api/mcp", Handler: http.NotFoundHandler()}}
	srv := httptest.NewServer(whoamiServer().Handler(fastmcp.Auth(provider), fastmcp.MCPPath("/api/mcp")))
	t.Cleanup(srv.Close)

	resp, _ := postWith(t, srv.URL, "")

	want := `Bearer scope="notes:read", resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/api/mcp"`
	if got := resp.Header.Get("WWW-Authenticate"); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestAuthRoutesServesTheProviderRoutes(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(fastmcp.AuthRoutes(notesTokens(), "/mcp"))
	t.Cleanup(srv.Close)
	cases := []struct {
		path   string
		status int
	}{
		{"/.well-known/oauth-protected-resource/mcp", http.StatusOK},
		{"/.well-known/oauth-protected-resource", http.StatusNotFound},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			t.Parallel()
			resp, _ := getPath(t, srv.URL+c.path)

			if resp.StatusCode != c.status {
				t.Fatalf("got %d", resp.StatusCode)
			}
		})
	}
}

func getPath(t *testing.T, url string) (reply, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := send(t, req)
	return r, r.body
}

func TestRunServesTheAuthRoutesBesideTheEndpoint(t *testing.T) {
	t.Parallel()
	ln := listen(t)
	runInBackground(t.Context(), whoamiServer(), fastmcp.WithListener(ln),
		fastmcp.WithHandlerOptions(fastmcp.Auth(notesTokens()), fastmcp.MCPPath("/api")))
	base := "http://" + ln.Addr().String()
	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/.well-known/oauth-protected-resource/mcp", http.StatusOK, "metadata"},
		{"/api", http.StatusMethodNotAllowed, "Method Not Allowed\n"},
		{"/mcp", http.StatusNotFound, "404 page not found\n"},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			t.Parallel()
			resp, body := getPath(t, base+c.path)

			if resp.StatusCode != c.status || body != c.body {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}
		})
	}
}

func TestRunChecksTheOriginOnTheAuthRoutes(t *testing.T) {
	t.Parallel()
	ln := listen(t)
	runInBackground(t.Context(), whoamiServer(), fastmcp.WithListener(ln), fastmcp.WithHandlerOptions(fastmcp.Auth(notesTokens())))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+ln.Addr().String()+"/.well-known/oauth-protected-resource/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://evil.example")

	resp := send(t, req)

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestWithAuthProtectsTheHandlerAndRun(t *testing.T) {
	t.Parallel()
	open := &tokenTable{tokens: map[string]*fastmcp.VerifiedToken{}}
	s := fastmcp.New("notes", withTestStateKey(), quiet(), fastmcp.WithAuth(notesTokens()))
	handler := httptest.NewServer(s.Handler())
	t.Cleanup(handler.Close)
	overridden := httptest.NewServer(fastmcp.New("notes", withTestStateKey(), quiet(), fastmcp.WithAuth(notesTokens())).Handler(fastmcp.Auth(open)))
	t.Cleanup(overridden.Close)
	ln := listen(t)
	runInBackground(t.Context(), fastmcp.New("notes", withTestStateKey(), quiet(), fastmcp.WithAuth(notesTokens())), fastmcp.WithListener(ln))
	base := "http://" + ln.Addr().String()

	handlerReply, _ := postWith(t, handler.URL, "")
	overriddenReply, _ := postWith(t, overridden.URL, "")
	runReply, _ := postWith(t, base+"/mcp", "")
	_, metadata := getPath(t, base+"/.well-known/oauth-protected-resource/mcp")

	got := []any{handlerReply.Header.Get("WWW-Authenticate"), overriddenReply.Header.Get("WWW-Authenticate"), runReply.StatusCode, metadata}
	want := []any{"Bearer " + notesChallenge, "Bearer", http.StatusUnauthorized, "metadata"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

// TestAuthRoutesFollowPythonsHostAndOriginRules checks the auth routes
// against Python FastMCP's guard, which lets a browser client on another
// origin read the protected resource metadata of a server on a public
// bind, while the MCP endpoint keeps the spec's check that an Origin names
// the Host.
func TestAuthRoutesFollowPythonsHostAndOriginRules(t *testing.T) {
	t.Parallel()
	auto := map[string]string{"FASTMCP_HTTP_HOST_ORIGIN_PROTECTION": "auto"}
	cases := map[string]struct {
		vars       map[string]string
		path, host string
		origin     string
		want       int
	}{
		"metadata cross origin":   {nil, "/.well-known/oauth-protected-resource/mcp", "api.example.com", "https://app.example.com", http.StatusOK},
		"endpoint cross origin":   {nil, "/mcp", "api.example.com", "https://app.example.com", http.StatusForbidden},
		"metadata with auto":      {auto, "/.well-known/oauth-protected-resource/mcp", "localhost", "https://evil.example", http.StatusForbidden},
		"metadata rebinding auto": {auto, "/.well-known/oauth-protected-resource/mcp", "evil.example", "", http.StatusMisdirectedRequest},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ln, port := wildcardListener(t)
			s := fastmcp.New("notes", withTestStateKey(), quiet(), env(c.vars), fastmcp.WithAuth(notesTokens()))
			runInBackground(t.Context(), s, fastmcp.WithListener(ln))
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+port+c.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = c.host
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}

			got := send(t, req)

			if got.StatusCode != c.want {
				t.Fatalf("status %d, want %d", got.StatusCode, c.want)
			}
		})
	}
}

func TestBaseAuthProviderBuildsTheResourceURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		provider fastmcp.BaseAuthProvider
		path     string
		want     string
	}{
		{"no base", fastmcp.BaseAuthProvider{}, "/mcp", ""},
		{"base", fastmcp.BaseAuthProvider{BaseURL: "https://api.example.com"}, "/mcp", "https://api.example.com/mcp"},
		{"base with a path", fastmcp.BaseAuthProvider{BaseURL: "https://API.example.com:443/v1/"}, "mcp", "https://api.example.com/v1/mcp"},
		{"resource base", fastmcp.BaseAuthProvider{BaseURL: "https://a.example", ResourceBaseURL: "http://b.example:8080"}, "/mcp", "http://b.example:8080/mcp"},
		{"no path", fastmcp.BaseAuthProvider{BaseURL: "https://api.example.com"}, "", "https://api.example.com/"},
		{"ipv6", fastmcp.BaseAuthProvider{BaseURL: "http://[::1]:80"}, "/mcp", "http://[::1]/mcp"},
		{"not http", fastmcp.BaseAuthProvider{BaseURL: "ftp://api.example.com"}, "/mcp", ""},
		{"not a URL", fastmcp.BaseAuthProvider{BaseURL: "http://[::1"}, "/mcp", ""},
		{"bad path", fastmcp.BaseAuthProvider{BaseURL: "https://api.example.com"}, "/%zz", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := c.provider.ResourceURL(c.path); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestBaseAuthProviderDefaultsTheScopes(t *testing.T) {
	t.Parallel()
	p := fastmcp.BaseAuthProvider{Scopes: []string{"read"}}

	got := [][]string{p.RequiredScopes(), p.ScopesSupported(), p.ChallengeScopes(nil), p.ChallengeScopes([]string{"write"})}

	if wireJSON(t, got) != `[["read"],["read"],["read"],["write"]]` || p.Routes("/mcp") != nil {
		t.Fatalf("got %v", got)
	}
}

func TestProtectedResourceMetadataURLInsertsTheWellKnownPath(t *testing.T) {
	t.Parallel()
	cases := []struct{ resource, want string }{
		{"https://api.example.com/mcp", "https://api.example.com/.well-known/oauth-protected-resource/mcp"},
		{"https://api.example.com/", "https://api.example.com/.well-known/oauth-protected-resource"},
		{"https://api.example.com", "https://api.example.com/.well-known/oauth-protected-resource"},
		{"HTTP://Localhost:80/v1/mcp", "http://localhost/.well-known/oauth-protected-resource/v1/mcp"},
		{"urn:example:mcp", ""},
	}
	for _, c := range cases {
		t.Run(c.resource, func(t *testing.T) {
			t.Parallel()
			if got := fastmcp.ProtectedResourceMetadataURL(c.resource); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
