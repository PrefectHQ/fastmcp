package providers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func supabaseProvider(t *testing.T, project *vendorIDP, mutate ...func(*providers.SupabaseOptions)) *routeServer {
	t.Helper()
	opts := providers.SupabaseOptions{ProjectURL: project.Base + "/", BaseURL: "http://localhost:8000/", Algorithm: "RS256", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	provider, err := providers.NewSupabase(opts)
	if err != nil {
		t.Fatal(err)
	}
	return newRouteServer(t, provider)
}

func TestSupabaseVerifiesTheProjectsTokens(t *testing.T) {
	t.Parallel()
	project := newVendorIDP(t, "supabase")
	s := supabaseProvider(t, project)
	cases := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"valid", map[string]any{"aud": "authenticated"}, "alice"},
		{"anon audience", map[string]any{"aud": "anon"}, "refused"},
		{"other project", map[string]any{"aud": "authenticated", "iss": project.Base + "/auth/v2"}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := verify(s.provider, project.Token(c.claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestSupabaseMetadata(t *testing.T) {
	t.Parallel()
	project := newVendorIDP(t, "supabase")
	s := supabaseProvider(t, project, func(o *providers.SupabaseOptions) {
		o.RequiredScopes = []string{"openid"}
		o.ResourceName = "Notes"
	})
	metadata := s.getJSON("/.well-known/oauth-protected-resource/mcp")
	if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{project.Issuer}) {
		t.Errorf("authorization_servers = %v, want %s", got, project.Issuer)
	}
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, []string{"openid"}) || metadata["resource_name"] != "Notes" {
		t.Errorf("metadata = %v", metadata)
	}
	forwarded := s.getJSON("/.well-known/oauth-authorization-server")
	if forwarded["issuer"] != project.Issuer {
		t.Errorf("forwarded metadata = %v", forwarded)
	}
}

func TestSupabaseAuthRoute(t *testing.T) {
	t.Parallel()
	cases := []struct{ route, want string }{
		{"", "https://abc123.supabase.co/auth/v1"},
		{"/custom/auth/", "https://abc123.supabase.co/custom/auth"},
		{"auth/v2", "https://abc123.supabase.co/auth/v2"},
	}
	for _, c := range cases {
		t.Run(c.route, func(t *testing.T) {
			t.Parallel()
			provider, err := providers.NewSupabase(providers.SupabaseOptions{ProjectURL: "https://abc123.supabase.co/", BaseURL: "https://mcp.example.com", AuthRoute: c.route, Logger: quiet})
			if err != nil {
				t.Fatal(err)
			}
			metadata := newRouteServer(t, provider).getJSON("/.well-known/oauth-protected-resource/mcp")
			if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{c.want}) {
				t.Errorf("authorization_servers = %v, want %s", got, c.want)
			}
		})
	}
}

func TestSupabaseAlgorithms(t *testing.T) {
	t.Parallel()
	cases := []struct{ algorithm, err string }{
		{"", ""},
		{"ES256", ""},
		{"RS256", ""},
		{"HS256", "symmetric"},
	}
	for _, c := range cases {
		t.Run(c.algorithm, func(t *testing.T) {
			t.Parallel()
			_, err := providers.NewSupabase(providers.SupabaseOptions{ProjectURL: "https://abc123.supabase.co", BaseURL: "https://mcp.example.com", Algorithm: c.algorithm, Logger: quiet})
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("err = %v, want %q", err, c.err)
			}
		})
	}
}

func TestSupabaseCustomVerifier(t *testing.T) {
	t.Parallel()
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: "secret", Algorithm: "HS256", RequiredScopes: []string{"custom"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := providers.NewSupabase(providers.SupabaseOptions{ProjectURL: "https://abc123.supabase.co", BaseURL: "https://mcp.example.com", TokenVerifier: custom, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider.RequiredScopes(); !slices.Equal(got, []string{"custom"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
}

func TestSupabaseNeedsAProjectURL(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewSupabase(providers.SupabaseOptions{BaseURL: "https://mcp.example.com", Logger: quiet}); err == nil || !strings.Contains(err.Error(), "ProjectURL") {
		t.Errorf("err = %v", err)
	}
}
