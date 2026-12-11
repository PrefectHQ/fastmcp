package providers_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// keycloakRealm is the realm in testdata/keycloak.json.
const keycloakRealm = "https://keycloak.example.com/realms/myrealm"

func TestKeycloakMetadata(t *testing.T) {
	t.Parallel()
	provider, err := providers.NewKeycloak(providers.KeycloakOptions{RealmURL: keycloakRealm + "/", BaseURL: "http://localhost:8000/", Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	metadata := newRouteServer(t, provider).getJSON("/.well-known/oauth-protected-resource/mcp")
	if got := metadata["authorization_servers"]; !slices.Equal(anyStrings(got), []string{keycloakRealm}) {
		t.Errorf("authorization_servers = %v", got)
	}
	if metadata["resource"] != "http://localhost:8000/mcp" {
		t.Errorf("resource = %v", metadata["resource"])
	}
	if got := provider.RequiredScopes(); !slices.Equal(got, []string{"openid"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
}

func TestKeycloakRequiredScopes(t *testing.T) {
	t.Parallel()
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: "secret", Algorithm: "HS256", RequiredScopes: []string{"custom"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		opts     providers.KeycloakOptions
		required []string
	}{
		{"default", providers.KeycloakOptions{}, []string{"openid"}},
		{"explicit", providers.KeycloakOptions{RequiredScopes: []string{"openid", "notes"}}, []string{"openid", "notes"}},
		{"empty", providers.KeycloakOptions{RequiredScopes: []string{}}, []string{}},
		{"custom verifier keeps its own", providers.KeycloakOptions{TokenVerifier: custom}, []string{"custom"}},
		{"custom verifier with explicit", providers.KeycloakOptions{TokenVerifier: custom, RequiredScopes: []string{"x"}}, []string{"x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.RealmURL, c.opts.BaseURL, c.opts.Logger = keycloakRealm, "http://localhost:8000", quiet
			provider, err := providers.NewKeycloak(c.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := provider.RequiredScopes(); !slices.Equal(got, c.required) {
				t.Errorf("RequiredScopes = %v, want %v", got, c.required)
			}
		})
	}
}

func TestKeycloakVerifiesTheRealmsTokens(t *testing.T) {
	t.Parallel()
	realm := newVendorIDP(t, "keycloak")
	provider, err := providers.NewKeycloak(providers.KeycloakOptions{
		RealmURL: realm.Issuer,
		BaseURL:  "http://localhost:8000",
		Audience: []string{"http://localhost:8000/mcp"},
		Logger:   quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour).Unix()
	cases := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"valid", map[string]any{"aud": "http://localhost:8000/mcp", "scope": "openid email", "exp": exp}, "alice"},
		{"no openid", map[string]any{"aud": "http://localhost:8000/mcp", "scope": "email", "exp": exp}, "refused"},
		{"other audience", map[string]any{"aud": "account", "scope": "openid", "exp": exp}, "refused"},
		{"other realm", map[string]any{"iss": realm.Issuer + "x", "aud": "http://localhost:8000/mcp", "scope": "openid", "exp": exp}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := verify(provider, realm.Token(c.claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestKeycloakRefusesMissingOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts providers.KeycloakOptions
		want string
	}{
		{"no realm", providers.KeycloakOptions{BaseURL: "http://localhost:8000"}, "RealmURL"},
		{"no base URL", providers.KeycloakOptions{RealmURL: keycloakRealm}, "BaseURL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.Logger = quiet
			if _, err := providers.NewKeycloak(c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

// anyStrings turns a decoded JSON array into strings.
func anyStrings(v any) []string {
	items, _ := v.([]any)
	out := []string{}
	for _, item := range items {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out
}
