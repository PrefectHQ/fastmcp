package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// forwarding returns the routes of a provider that forwards the metadata
// at urls, served by a test server.
func forwarding(t *testing.T, urls ...string) string {
	t.Helper()
	p := remote(t, auth.RemoteAuthOptions{
		TokenVerifier:                   staticTokens(),
		AuthorizationServers:            []string{"https://login.example.com"},
		BaseURL:                         "https://api.example.com",
		AuthorizationServerMetadataURLs: urls,
		AuthorizationServerName:         "Login",
	})
	srv := httptest.NewServer(fastmcp.AuthRoutes(p, "/mcp"))
	t.Cleanup(srv.Close)
	return srv.URL + "/.well-known/oauth-authorization-server"
}

// fetch sends a request with method to url and returns the status, the
// Allow header, and the body.
func fetch(t *testing.T, method, url string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Allow"), string(body)
}

func TestRemoteAuthProviderForwardsTheAuthorizationServerMetadata(t *testing.T) {
	t.Parallel()
	idp := newIDP(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	url := forwarding(t, closed.URL, idp.MetadataURL())

	var bodies []string
	for range 3 {
		status, _, body := fetch(t, http.MethodGet, url)
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		bodies = append(bodies, body)
	}

	want := `{"authorization_endpoint":"` + idp.URL + `/authorize","introspection_endpoint":"` + idp.IntrospectionURL() +
		`","issuer":"` + idp.URL + `","jwks_uri":"` + idp.JWKSURI() + `","token_endpoint":"` + idp.URL + `/token"}`
	if bodies[0] != want || bodies[2] != want || idp.Requests(idp.MetadataURL()) != 1 {
		t.Fatalf("got %q after %d fetches", bodies, idp.Requests(idp.MetadataURL()))
	}
}

func TestRemoteAuthProviderAnswers500WhenNoMetadataURLAnswers(t *testing.T) {
	t.Parallel()
	notJSON := serveBody(t, http.StatusOK, nil, []byte("<html>"))
	redirect := serveBody(t, http.StatusFound, http.Header{"Location": {newIDP(t).MetadataURL()}}, nil)
	for _, upstream := range []string{notJSON, redirect} {
		t.Run(upstream, func(t *testing.T) {
			t.Parallel()
			status, _, body := fetch(t, http.MethodGet, forwarding(t, upstream))

			if want := `{"error":"server_error","error_description":"Failed to fetch Login metadata"}`; status != 500 || body != want {
				t.Fatalf("got %d %q", status, body)
			}
		})
	}
}

func TestRemoteAuthProviderServesTheAuthorizationServerMetadataOnlyToGet(t *testing.T) {
	t.Parallel()
	url := forwarding(t, newIDP(t).MetadataURL())

	status, allow, body := fetch(t, http.MethodPost, url)

	if status != http.StatusMethodNotAllowed || allow != "GET, HEAD" || body != "Method Not Allowed" {
		t.Fatalf("got %d %q %q", status, allow, body)
	}
}

func TestRemoteAuthProviderForwardsNoMetadataByDefault(t *testing.T) {
	t.Parallel()
	p := remote(t, auth.RemoteAuthOptions{
		TokenVerifier:        staticTokens(),
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})

	if routes := p.Routes("/mcp"); len(routes) != 1 {
		t.Fatalf("got %d routes", len(routes))
	}
}
