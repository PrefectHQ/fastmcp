package providers_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func authKitProvider(t *testing.T, domain *vendorIDP, mutate ...func(*providers.AuthKitOptions)) *providers.AudienceBoundProvider {
	t.Helper()
	opts := providers.AuthKitOptions{Domain: domain.Issuer + "/", BaseURL: "http://localhost:8000/", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	provider, err := providers.NewAuthKit(opts)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestAuthKitBindsTheAudienceToTheResourceURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		resource string
		mcpPath  string
		aud      any
		want     string
	}{
		{"resource URL", "", "/mcp", "http://localhost:8000/mcp", "alice"},
		{"resource URL in a list", "", "/mcp", []any{"other", "http://localhost:8000/mcp"}, "alice"},
		{"another server", "", "/mcp", "http://localhost:9000/mcp", "refused"},
		{"another path", "", "/mcp", "http://localhost:8000/other", "refused"},
		{"no audience", "", "/mcp", nil, "refused"},
		{"no mcp path binds the base URL", "", "", "http://localhost:8000/", "alice"},
		{"resource base URL", "https://api.example.com", "/mcp", "https://api.example.com/mcp", "alice"},
		{"base URL with a resource base URL", "https://api.example.com", "/mcp", "http://localhost:8000/mcp", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			domain := newVendorIDP(t, "authkit")
			provider := authKitProvider(t, domain, func(o *providers.AuthKitOptions) { o.ResourceBaseURL = c.resource })
			provider.Routes(c.mcpPath)
			claims := map[string]any{}
			if c.aud != nil {
				claims["aud"] = c.aud
			}
			if got := verify(provider, domain.Token(claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAudienceBoundBeforeRoutesIsTheDefaultPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		aud  string
		want string
	}{
		{"default path", "http://localhost:8000/mcp", "alice"},
		{"another server", "https://other-server.example/mcp", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			domain := newVendorIDP(t, "authkit")
			provider := authKitProvider(t, domain)
			if got := verify(provider, domain.Token(map[string]any{"aud": c.aud})); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAudienceBoundRoutesRebinds(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "authkit")
	provider := authKitProvider(t, domain)
	provider.Routes("/api")
	got := []string{
		verify(provider, domain.Token(map[string]any{"aud": "http://localhost:8000/api"})),
		verify(provider, domain.Token(map[string]any{"aud": "http://localhost:8000/mcp"})),
	}
	if !slices.Equal(got, []string{"alice", "refused"}) {
		t.Errorf("verify = %v", got)
	}
}

func TestAudienceBoundInMultiAuth(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		aud  string
		want string
	}{
		{"this server", "http://localhost:8000/api", "alice"},
		{"another server", "https://other-server.example/mcp", "refused"},
		{"the default path", "http://localhost:8000/mcp", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			domain := newVendorIDP(t, "authkit")
			multi, err := auth.NewMultiAuth(auth.MultiAuthOptions{
				BaseURL:   "http://localhost:8000",
				Verifiers: []auth.Source{{Verifier: authKitProvider(t, domain)}},
			})
			if err != nil {
				t.Fatal(err)
			}
			multi.Routes("/api")
			got := verify(multi, domain.Token(map[string]any{"aud": c.aud}))
			if got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAuthKitRefusesAnotherIssuer(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "authkit")
	provider := authKitProvider(t, domain)
	provider.Routes("/mcp")
	if got := verify(provider, domain.Token(map[string]any{"iss": "https://evil.authkit.app", "aud": "http://localhost:8000/mcp"})); got != "refused" {
		t.Errorf("verify = %q", got)
	}
}

func TestAuthKitCustomVerifierKeepsItsAudience(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "authkit")
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: domain.JWKSURI(), Issuer: []string{domain.Issuer}, Audience: []string{"custom"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	provider := authKitProvider(t, domain, func(o *providers.AuthKitOptions) { o.TokenVerifier = custom })
	provider.Routes("/mcp")
	if got := verify(provider, domain.Token(map[string]any{"aud": "custom"})); got != "alice" {
		t.Errorf("verify = %q", got)
	}
}

func TestAuthKitMetadata(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "authkit")
	s := newRouteServer(t, authKitProvider(t, domain, func(o *providers.AuthKitOptions) { o.ScopesSupported = []string{"openid", "profile"} }))
	metadata := s.getJSON("/.well-known/oauth-protected-resource/mcp")
	// AuthKit's issuer has no path, and the advertised server keeps it
	// so, since a client compares it with the issuer of the metadata.
	if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{domain.Issuer}) {
		t.Errorf("authorization_servers = %v, want %s", got, domain.Issuer)
	}
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, []string{"openid", "profile"}) {
		t.Errorf("scopes_supported = %v", got)
	}
	forwarded := s.getJSON("/.well-known/oauth-authorization-server")
	if forwarded["registration_endpoint"] != domain.Issuer+"/oauth2/register" {
		t.Errorf("forwarded metadata = %v", forwarded)
	}
}

func TestAuthKitMetadataForwardingFailure(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "authkit")
	domain.Handle("/.well-known/oauth-authorization-server", http.NotFoundHandler())
	s := newRouteServer(t, authKitProvider(t, domain))
	if rec := s.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "AuthKit") {
		t.Errorf("forwarded metadata = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAuthKitNeedsADomain(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewAuthKit(providers.AuthKitOptions{BaseURL: "https://mcp.example.com"}); err == nil || !strings.Contains(err.Error(), "Domain") {
		t.Errorf("err = %v", err)
	}
}

func TestAudienceBoundProviderNeedsABaseURL(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewAuthKit(providers.AuthKitOptions{Domain: "https://your-app.authkit.app"}); err == nil || !strings.Contains(err.Error(), "BaseURL") {
		t.Errorf("err = %v", err)
	}
}
