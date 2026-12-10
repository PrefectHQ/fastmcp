package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

func TestProtectedResourceMetadataNormalizesItsURLs(t *testing.T) {
	t.Parallel()
	m := auth.ProtectedResourceMetadata{
		Resource:              "HTTP://[::1]:80/mcp",
		AuthorizationServers:  []string{"https://Auth.example.com:443", "http://auth.example.com:8080/a&b"},
		ResourceDocumentation: "https://docs.example.com",
	}

	got, err := m.MarshalJSON()

	want := `{"resource":"http://[::1]/mcp","authorization_servers":["https://auth.example.com","http://auth.example.com:8080/a&b"],` +
		`"bearer_methods_supported":["header"],"resource_documentation":"https://docs.example.com"}`
	if err != nil || string(got) != want {
		t.Fatalf("got %s, %v", got, err)
	}
}

func TestNewProtectedResourceRouteRefusesInvalidMetadata(t *testing.T) {
	t.Parallel()
	servers := []string{"https://auth.example.com"}
	cases := []struct {
		name string
		m    auth.ProtectedResourceMetadata
	}{
		{"resource not a URL", auth.ProtectedResourceMetadata{Resource: "http://[::1", AuthorizationServers: servers}},
		{"resource not http", auth.ProtectedResourceMetadata{Resource: "urn:example:mcp", AuthorizationServers: servers}},
		{"no authorization server", auth.ProtectedResourceMetadata{Resource: "https://api.example.com/mcp"}},
		{"authorization server not http", auth.ProtectedResourceMetadata{Resource: "https://api.example.com/mcp", AuthorizationServers: []string{"auth.example.com"}}},
		{"documentation not http", auth.ProtectedResourceMetadata{
			Resource: "https://api.example.com/mcp", AuthorizationServers: servers, ResourceDocumentation: "docs",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auth.NewProtectedResourceRoute(c.m); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestNewRemoteAuthProviderRefusesIncompleteOptions(t *testing.T) {
	t.Parallel()
	verifier := staticTokens()
	servers := []string{"https://auth.example.com"}
	cases := []struct {
		name string
		opts auth.RemoteAuthOptions
	}{
		{"no verifier", auth.RemoteAuthOptions{AuthorizationServers: servers, BaseURL: "https://api.example.com"}},
		{"no authorization server", auth.RemoteAuthOptions{TokenVerifier: verifier, BaseURL: "https://api.example.com"}},
		{"no base URL", auth.RemoteAuthOptions{TokenVerifier: verifier, AuthorizationServers: servers}},
		{"base URL not http", auth.RemoteAuthOptions{TokenVerifier: verifier, AuthorizationServers: servers, BaseURL: "ftp://api.example.com"}},
		{"authorization server not a URL", auth.RemoteAuthOptions{
			TokenVerifier: verifier, AuthorizationServers: []string{"auth"}, BaseURL: "https://api.example.com",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auth.NewRemoteAuthProvider(c.opts); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestRemoteAuthProviderServesNoRouteForAnInvalidPath(t *testing.T) {
	t.Parallel()
	p := remote(t, auth.RemoteAuthOptions{
		TokenVerifier: staticTokens(), AuthorizationServers: []string{"https://auth.example.com"}, BaseURL: "https://api.example.com",
	})

	if routes := p.Routes("/%zz"); routes != nil {
		t.Fatalf("got %v", routes)
	}
}

// renamedScopes is a verifier whose challenges ask for full URI scopes.
type renamedScopes struct{ *auth.StaticTokenVerifier }

func (renamedScopes) ChallengeScopes(required []string) []string {
	return append([]string{"api://"}, required...)
}

func TestRemoteAuthProviderTakesScopesFromItsVerifier(t *testing.T) {
	t.Parallel()
	p := remote(t, auth.RemoteAuthOptions{
		TokenVerifier:        renamedScopes{staticTokens("read")},
		AuthorizationServers: []string{"https://auth.example.com"},
		BaseURL:              "https://api.example.com",
	})

	got := [][]string{p.RequiredScopes(), p.ScopesSupported(), p.ChallengeScopes(nil), p.ChallengeScopes([]string{"write"})}

	if b, _ := json.Marshal(got); string(b) != `[["read"],["read"],["api://"],["api://","write"]]` {
		t.Fatalf("got %s", b)
	}
}

func TestRemoteAuthProviderServesItsMetadataThroughTheServer(t *testing.T) {
	t.Parallel()
	p := remote(t, auth.RemoteAuthOptions{
		TokenVerifier: staticTokens(), AuthorizationServers: []string{"https://auth.example.com"}, BaseURL: "https://api.example.com",
	})
	srv := httptest.NewServer(fastmcp.AuthRoutes(p, "/mcp"))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/.well-known/oauth-protected-resource/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	err = json.NewDecoder(resp.Body).Decode(&doc)
	_ = resp.Body.Close()

	if err != nil || doc["resource"] != "https://api.example.com/mcp" {
		t.Fatalf("got %v, %v", doc, err)
	}
}

func TestStaticTokenVerifierReturnsAnEmptyScopeList(t *testing.T) {
	t.Parallel()
	v := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"t": {ClientID: "c"}}}

	got, err := v.VerifyToken(t.Context(), "t")

	if err != nil || got.Scopes == nil || len(got.Scopes) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}
