package providers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// scalekitResource is the resource in testdata/scalekit.json.
const scalekitResource = "res_92015146095"

func scalekitProvider(t *testing.T, env *vendorIDP, mutate ...func(*providers.ScalekitOptions)) *routeServer {
	t.Helper()
	opts := providers.ScalekitOptions{EnvironmentURL: env.Base + "/", ResourceID: scalekitResource, BaseURL: "http://localhost:8000", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	provider, err := providers.NewScalekit(opts)
	if err != nil {
		t.Fatal(err)
	}
	return newRouteServer(t, provider)
}

func TestScalekitAcceptsBothIssuers(t *testing.T) {
	t.Parallel()
	env := newVendorIDP(t, "scalekit")
	s := scalekitProvider(t, env)
	cases := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"environment issuer", map[string]any{"iss": env.Base, "aud": scalekitResource}, "alice"},
		{"resource issuer", map[string]any{"aud": scalekitResource}, "alice"},
		{"unknown issuer", map[string]any{"iss": env.Base + "/resources/other", "aud": scalekitResource}, "refused"},
		{"other resource", map[string]any{"aud": "res_other"}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := verify(s.provider, env.Token(c.claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestScalekitMetadata(t *testing.T) {
	t.Parallel()
	env := newVendorIDP(t, "scalekit")
	s := scalekitProvider(t, env, func(o *providers.ScalekitOptions) { o.RequiredScopes = []string{"todo:read"} })
	metadata := s.getJSON("/.well-known/oauth-protected-resource/mcp")
	if got := anyStrings(metadata["authorization_servers"]); !slices.Equal(got, []string{env.Issuer}) {
		t.Errorf("authorization_servers = %v, want %s", got, env.Issuer)
	}
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, []string{"todo:read"}) {
		t.Errorf("scopes_supported = %v", got)
	}
	if forwarded := s.getJSON("/.well-known/oauth-authorization-server"); forwarded["issuer"] != env.Issuer {
		t.Errorf("forwarded metadata = %v", forwarded)
	}
}

func TestScalekitRequiredScopes(t *testing.T) {
	t.Parallel()
	env := newVendorIDP(t, "scalekit")
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{PublicKey: "secret", Algorithm: "HS256", RequiredScopes: []string{"custom"}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		opts func(*providers.ScalekitOptions)
		want []string
	}{
		{"none by default", func(*providers.ScalekitOptions) {}, nil},
		{"given", func(o *providers.ScalekitOptions) { o.RequiredScopes = []string{"todo:read"} }, []string{"todo:read"}},
		{"custom verifier", func(o *providers.ScalekitOptions) { o.TokenVerifier = custom }, []string{"custom"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := scalekitProvider(t, env, c.opts).provider.RequiredScopes(); !slices.Equal(got, c.want) {
				t.Errorf("RequiredScopes = %v, want %v", got, c.want)
			}
		})
	}
	s := scalekitProvider(t, env, func(o *providers.ScalekitOptions) { o.RequiredScopes = []string{"todo:write"} })
	if got := verify(s.provider, env.Token(map[string]any{"aud": scalekitResource, "scope": "todo:read"})); got != "refused" {
		t.Errorf("verify without the scope = %q", got)
	}
}

func TestScalekitRefusesMissingOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts providers.ScalekitOptions
		want string
	}{
		{"no environment", providers.ScalekitOptions{ResourceID: "res_1", BaseURL: "http://localhost:8000"}, "EnvironmentURL"},
		{"no resource", providers.ScalekitOptions{EnvironmentURL: "https://env.scalekit.com", BaseURL: "http://localhost:8000"}, "ResourceID"},
		{"no base URL", providers.ScalekitOptions{EnvironmentURL: "https://env.scalekit.com", ResourceID: "res_1"}, "BaseURL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.Logger = quiet
			if _, err := providers.NewScalekit(c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}
