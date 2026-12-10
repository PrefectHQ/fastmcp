package auth_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
)

// bearerVector is a request that Python FastMCP's HTTP app answered,
// written by interop/testdata/jwt_vectors.py, with the response's status,
// the headers that matter, and body.
type bearerVector struct {
	Provider string            `json:"provider"`
	Request  string            `json:"request"`
	Method   string            `json:"method"`
	Target   string            `json:"target"`
	Headers  map[string]string `json:"headers"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	} `json:"response"`
}

// keptHeaders are the response headers the vectors record.
var keptHeaders = []string{
	"Allow", "Cache-Control", "Content-Type", "WWW-Authenticate", "Vary",
	"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers",
	"Access-Control-Max-Age", "Access-Control-Expose-Headers", "Access-Control-Allow-Credentials",
}

// staticTokens are the vectors' tokens.
func staticTokens(required ...string) *auth.StaticTokenVerifier {
	return &auth.StaticTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: required},
		Tokens: map[string]auth.StaticToken{
			"good":   {ClientID: "client-1", Scopes: []string{"read", "write"}, Subject: "user-1"},
			"narrow": {ClientID: "client-1", Scopes: []string{}, Subject: "user-1"},
			"stale":  {ClientID: "client-1", Scopes: []string{"read"}, ExpiresAt: time.Unix(946684800, 0)},
		},
	}
}

func remote(t *testing.T, opts auth.RemoteAuthOptions) fastmcp.AuthProvider {
	t.Helper()
	p, err := auth.NewRemoteAuthProvider(opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// vectorProviders build the providers the vectors name, as the Python
// script builds them.
var vectorProviders = map[string]func(*testing.T) fastmcp.AuthProvider{
	"verifier": func(t *testing.T) fastmcp.AuthProvider {
		t.Helper()
		return staticTokens("read")
	},
	"verifier without scopes": func(t *testing.T) fastmcp.AuthProvider {
		t.Helper()
		return staticTokens()
	},
	"remote": func(t *testing.T) fastmcp.AuthProvider {
		t.Helper()
		return remote(t, auth.RemoteAuthOptions{
			TokenVerifier:         staticTokens("read"),
			AuthorizationServers:  []string{"https://auth.example.com"},
			BaseURL:               "https://api.example.com",
			ResourceName:          "Notes API",
			ResourceDocumentation: "https://docs.example.com/notes",
		})
	},
	"remote with scope check": func(t *testing.T) fastmcp.AuthProvider {
		t.Helper()
		return remote(t, auth.RemoteAuthOptions{
			TokenVerifier:        staticTokens(),
			AuthorizationServers: []string{"https://auth.example.com/tenant/"},
			BaseURL:              "https://API.example.com:443/v1/",
			RequiredScopes:       []string{"read", "write"},
			ChallengeScopes:      []string{"api://notes/read", "api://notes/write"},
			ScopesSupported:      []string{"read", "write", "admin"},
		})
	},
	"remote at the root": func(t *testing.T) fastmcp.AuthProvider {
		t.Helper()
		return remote(t, auth.RemoteAuthOptions{
			TokenVerifier:        staticTokens(),
			AuthorizationServers: []string{"https://auth.example.com"},
			BaseURL:              "http://localhost:8000",
		})
	},
}

// serveProvider serves a server protected by p, with its routes, as the
// Python app the vectors come from: the endpoint at /mcp and no Host or
// Origin checks, which Python's http_app leaves off.
func serveProvider(t *testing.T, p fastmcp.AuthProvider) string {
	t.Helper()
	s := fastmcp.New("golden", fastmcp.WithLogger(slog.New(slog.DiscardHandler)))
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Handler(fastmcp.Auth(p), fastmcp.HostOriginProtection(false)))
	mux.Handle("/.well-known/", fastmcp.AuthRoutes(p, "/mcp"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestBearerAuthAnswersAsPythonDoes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/bearer_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []bearerVector `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, c := range vectors.Cases {
		t.Run(c.Provider+"/"+c.Request, func(t *testing.T) {
			t.Parallel()
			base := serveProvider(t, vectorProviders[c.Provider](t))
			req, err := http.NewRequestWithContext(t.Context(), c.Method, base+c.Target, nil)
			if err != nil {
				t.Fatal(err)
			}
			for name, value := range c.Headers {
				req.Header[http.CanonicalHeaderKey(name)] = []string{value}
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
			if resp.StatusCode != c.Response.Status {
				t.Errorf("status %d, want %d", resp.StatusCode, c.Response.Status)
			}
			got := map[string]string{}
			for _, name := range keptHeaders {
				if values := resp.Header.Values(name); len(values) > 0 {
					got[strings.ToLower(name)] = strings.Join(values, ", ")
				}
			}
			if a, b := asJSON(t, got), asJSON(t, c.Response.Headers); !jsonEqual(a, b) {
				t.Errorf("headers\n got %v\nwant %v", a, b)
			}
			// A server sends no body for HEAD; the vectors' ASGI driver
			// records the one the app writes.
			if want := c.Response.Body; c.Method != http.MethodHead && string(body) != want {
				t.Errorf("body\n got %s\nwant %s", body, want)
			}
		})
	}
}
