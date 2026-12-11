package providers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func authplaneProvider(t *testing.T, server *vendorIDP, mutate ...func(*providers.AuthplaneOptions)) *providers.AudienceBoundProvider {
	t.Helper()
	// The fake authorization server signs with RS256.
	opts := providers.AuthplaneOptions{Issuer: server.Issuer + "/", BaseURL: "http://localhost:8000/", Algorithm: "RS256", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	provider, err := providers.NewAuthplane(opts)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestAuthplaneVerifies(t *testing.T) {
	t.Parallel()
	resource := "http://localhost:8000/mcp"
	cases := []struct {
		name     string
		audience []string
		claims   map[string]any
		want     string
	}{
		{"bound to the resource URL", nil, map[string]any{"aud": resource}, "alice"},
		{"another server", nil, map[string]any{"aud": "http://localhost:9000/mcp"}, "refused"},
		{"DPoP-bound", nil, map[string]any{"aud": resource, "cnf": map[string]any{"jkt": "thumbprint"}}, "refused"},
		{"explicit audience", []string{"custom"}, map[string]any{"aud": "custom"}, "alice"},
		{"explicit audience is not rewritten", []string{"custom"}, map[string]any{"aud": resource}, "refused"},
		{"explicit audience refuses DPoP-bound", []string{"custom"}, map[string]any{"aud": "custom", "cnf": map[string]any{}}, "refused"},
		{"other issuer", nil, map[string]any{"aud": resource, "iss": "https://evil.example.com"}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			server := newVendorIDP(t, "authplane")
			provider := authplaneProvider(t, server, func(o *providers.AuthplaneOptions) { o.Audience = c.audience })
			provider.Routes("/mcp")
			if got := verify(provider, server.Token(c.claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAuthplaneCustomVerifierIsUsedAsIs(t *testing.T) {
	t.Parallel()
	server := newVendorIDP(t, "authplane")
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: server.JWKSURI(), Issuer: []string{server.Issuer}, RequiredScopes: []string{"custom"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	provider := authplaneProvider(t, server, func(o *providers.AuthplaneOptions) {
		o.TokenVerifier = custom
		o.Algorithm = "HS256"
	})
	provider.Routes("/mcp")
	token := server.Token(map[string]any{"aud": "anything", "scope": "custom", "cnf": map[string]any{}})
	if got := verify(provider, token); got != "alice" {
		t.Errorf("verify = %q", got)
	}
	if got := provider.RequiredScopes(); !slices.Equal(got, []string{"custom"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
}

func TestAuthplaneScopes(t *testing.T) {
	t.Parallel()
	server := newVendorIDP(t, "authplane")
	cases := []struct {
		name               string
		required, supports []string
		wantRequired       []string
		wantAdvertised     []string
	}{
		{"none by default", nil, nil, []string{}, []string{}},
		{"advertised default to required", []string{"tools/read"}, nil, []string{"tools/read"}, []string{"tools/read"}},
		{"advertised may exceed required", []string{"tools/read"}, []string{"tools/read", "tools/call"}, []string{"tools/read"}, []string{"tools/read", "tools/call"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			provider := authplaneProvider(t, server, func(o *providers.AuthplaneOptions) {
				o.RequiredScopes, o.ScopesSupported = c.required, c.supports
			})
			metadata := newRouteServer(t, provider).getJSON("/.well-known/oauth-protected-resource/mcp")
			if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, c.wantAdvertised) || !slices.Equal(provider.RequiredScopes(), c.wantRequired) {
				t.Errorf("scopes_supported = %v, required = %v", got, provider.RequiredScopes())
			}
		})
	}
}

func TestAuthplaneMetadata(t *testing.T) {
	t.Parallel()
	server := newVendorIDP(t, "authplane")
	metadata := newRouteServer(t, authplaneProvider(t, server)).getJSON("/.well-known/oauth-protected-resource/mcp")
	// A root issuer is advertised without a trailing slash, as Authplane
	// names itself, since a client compares the two.
	if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{server.Issuer}) || metadata["resource"] != "http://localhost:8000/mcp" {
		t.Errorf("metadata = %v", metadata)
	}
}

func TestAuthplaneAlgorithms(t *testing.T) {
	t.Parallel()
	cases := []struct{ algorithm, err string }{
		{"", ""},
		{"ES256", ""},
		{"RS256", ""},
		{"HS256", "unsupported"},
		{"none", "unsupported"},
		{"PS256", "unsupported"},
	}
	for _, c := range cases {
		t.Run(c.algorithm, func(t *testing.T) {
			t.Parallel()
			_, err := providers.NewAuthplane(providers.AuthplaneOptions{Issuer: "https://auth.example.com", BaseURL: "https://mcp.example.com", Algorithm: c.algorithm, Logger: quiet})
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("err = %v, want %q", err, c.err)
			}
		})
	}
}

func TestAuthplaneNeedsAnIssuer(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewAuthplane(providers.AuthplaneOptions{BaseURL: "https://mcp.example.com"}); err == nil || !strings.Contains(err.Error(), "Issuer") {
		t.Errorf("err = %v", err)
	}
}
