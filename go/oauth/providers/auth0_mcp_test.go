package providers_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func auth0MCPProvider(t *testing.T, tenant *vendorIDP, mutate ...func(*providers.Auth0MCPOptions)) *providers.AudienceBoundProvider {
	t.Helper()
	opts := providers.Auth0MCPOptions{ConfigURL: tenant.Issuer + ".well-known/openid-configuration", BaseURL: "http://localhost:8000/", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	provider, err := providers.NewAuth0MCP(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestAuth0MCPVerifiesTheTenantsTokens(t *testing.T) {
	t.Parallel()
	resource := "http://localhost:8000/mcp"
	cases := []struct {
		name     string
		required []string
		claims   map[string]any
		want     string
	}{
		{"valid", nil, map[string]any{"aud": resource}, "alice"},
		{"other audience", nil, map[string]any{"aud": "https://api.example.com"}, "refused"},
		{"other issuer", nil, map[string]any{"aud": resource, "iss": "https://evil.auth0.com/"}, "refused"},
		{"required scope", []string{"read:notes"}, map[string]any{"aud": resource, "scope": "openid read:notes"}, "alice"},
		{"required permission in a list", []string{"read:notes"}, map[string]any{"aud": resource, "permissions": []any{"read:notes"}}, "alice"},
		{"required permission in a string", []string{"read:notes", "write:notes"}, map[string]any{"aud": resource, "permissions": "read:notes write:notes"}, "alice"},
		{"missing permission", []string{"write:notes"}, map[string]any{"aud": resource, "permissions": []any{"read:notes"}}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tenant := newVendorIDP(t, "auth0")
			provider := auth0MCPProvider(t, tenant, func(o *providers.Auth0MCPOptions) { o.RequiredScopes = c.required })
			provider.Routes("/mcp")
			if got := verify(provider, tenant.Token(c.claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAuth0MCPMetadata(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	s := newRouteServer(t, auth0MCPProvider(t, tenant, func(o *providers.Auth0MCPOptions) { o.ScopesSupported = []string{"read:notes"} }))
	metadata := s.getJSON("/.well-known/oauth-protected-resource/mcp")
	if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{strings.TrimSuffix(tenant.Issuer, "/")}) {
		t.Errorf("authorization_servers = %v", got)
	}
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, []string{"read:notes"}) {
		t.Errorf("scopes_supported = %v", got)
	}
	forwarded := s.getJSON("/.well-known/oauth-authorization-server")
	if forwarded["token_endpoint"] != tenant.Doc["token_endpoint"] {
		t.Errorf("forwarded metadata = %v", forwarded)
	}
	if rec := s.do("GET", "/register", nil); rec.Code != 404 {
		t.Errorf("/register = %d, want no such route", rec.Code)
	}
}

func TestAuth0MCPCustomVerifierIsKept(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: tenant.JWKSURI(), Issuer: []string{tenant.Issuer}, Audience: []string{"https://api.example.com"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	provider := auth0MCPProvider(t, tenant, func(o *providers.Auth0MCPOptions) { o.TokenVerifier = custom })
	provider.Routes("/mcp")
	if got := verify(provider, tenant.Token(map[string]any{"aud": "https://api.example.com"})); got != "alice" {
		t.Errorf("verify = %q", got)
	}
}

func TestAuth0MCPRefusals(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	cases := []struct {
		name string
		opts providers.Auth0MCPOptions
		want string
	}{
		{"no config URL", providers.Auth0MCPOptions{BaseURL: "http://localhost:8000"}, "ConfigURL"},
		{"discovery fails", providers.Auth0MCPOptions{ConfigURL: tenant.Issuer + "missing", BaseURL: "http://localhost:8000"}, "OIDC configuration"},
		{"no JWKS URI", providers.Auth0MCPOptions{ConfigURL: tenant.Issuer + "partial/.well-known/openid-configuration", Discovery: oauth.DiscoveryOptions{SkipStrictChecks: true}, BaseURL: "http://localhost:8000"}, "JWKS"},
	}
	tenant.Handle("/partial/.well-known/openid-configuration", remoteJSONHandler(map[string]any{"issuer": tenant.Issuer}))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := providers.NewAuth0MCP(t.Context(), c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

func TestAuth0JWTVerifierScopes(t *testing.T) {
	t.Parallel()
	tenant := newVendorIDP(t, "auth0")
	verifier, err := providers.NewAuth0JWTVerifier(auth.JWTOptions{JWKSURI: tenant.JWKSURI(), Issuer: []string{tenant.Issuer}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		claims map[string]any
		want   []string
	}{
		{"scope only", map[string]any{"scope": "openid email"}, []string{"openid", "email"}},
		{"permissions list", map[string]any{"scope": "openid", "permissions": []any{"read:notes", json.Number("7"), true, false, nil, []any{"x"}}}, []string{"openid", "read:notes", "7", "True", "False", "None", "[x]"}},
		{"permissions string", map[string]any{"permissions": "read:notes  write:notes"}, []string{"read:notes", "write:notes"}},
		{"permissions of another type", map[string]any{"permissions": map[string]any{"x": 1}}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			verified, err := verifier.VerifyToken(t.Context(), tenant.Token(c.claims))
			if err != nil || !slices.Equal(verified.Scopes, c.want) {
				t.Errorf("scopes = %v, %v, want %v", verified, err, c.want)
			}
		})
	}
}

func TestNewAuth0JWTVerifierRefusesBadOptions(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewAuth0JWTVerifier(auth.JWTOptions{}); err == nil {
		t.Error("NewAuth0JWTVerifier took no key")
	}
}

// remoteJSONHandler answers every request with body as JSON.
func remoteJSONHandler(body any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
}
