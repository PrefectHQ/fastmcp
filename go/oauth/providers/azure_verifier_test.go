package providers_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// newAzureVerifier returns a verifier whose requests for Entra ID's keys
// go to a vendorIDP serving doc.
func newAzureVerifier(t *testing.T, doc string, opts providers.AzureVerifierOptions) (*providers.AzureJWTVerifier, *vendorIDP) {
	t.Helper()
	v := newVendorIDP(t, doc)
	opts.HTTPClient = &http.Client{Transport: &azureTransport{v: v}}
	opts.Logger = quiet
	verifier, err := providers.NewAzureJWTVerifier(opts)
	if err != nil {
		t.Fatal(err)
	}
	return verifier, v
}

func TestAzureJWTVerifierVerifies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		opts   providers.AzureVerifierOptions
		claims map[string]any
		want   string
	}{
		{"short-form scopes", providers.AzureVerifierOptions{RequiredScopes: []string{"access_as_user"}}, map[string]any{"scp": "access_as_user read"}, "alice"},
		{"missing scope", providers.AzureVerifierOptions{RequiredScopes: []string{"access_as_user"}}, map[string]any{"scp": "read"}, "refused"},
		{"client ID audience", providers.AzureVerifierOptions{}, map[string]any{"aud": "app-id"}, "alice"},
		{"custom identifier URI audience", providers.AzureVerifierOptions{IdentifierURI: "api://notes"}, map[string]any{"aud": "api://notes"}, "alice"},
		{"wrong audience", providers.AzureVerifierOptions{}, map[string]any{"aud": "api://other"}, "refused"},
		{"another tenant", providers.AzureVerifierOptions{}, map[string]any{"iss": azureIssuer("attacker")}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := c.opts
			opts.ClientID, opts.TenantID = "app-id", azureTenant
			verifier, v := newAzureVerifier(t, "azure-tenant", opts)
			claims := map[string]any{"iss": azureIssuer(azureTenant), "aud": "api://app-id"}
			for k, value := range c.claims {
				claims[k] = value
			}
			if got := verify(verifier, v.Token(claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAzureJWTVerifierMultiTenant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		tenant string
		want   string
	}{
		{"allowed", azureTenant, "alice"},
		{"not allowed", "99999999-0000-0000-0000-000000000000", "refused"},
		{"the template itself", "{tenantid}", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			verifier, v := newAzureVerifier(t, "azure", providers.AzureVerifierOptions{ClientID: "app-id", TenantID: "common", AllowedTenants: []string{azureTenant}})
			if got := verify(verifier, v.Token(map[string]any{"iss": azureIssuer(c.tenant), "aud": "app-id"})); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAzureJWTVerifierScopes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		opts      providers.AzureVerifierOptions
		required  []string
		supported []string
		challenge []string
	}{
		{"prefixed", providers.AzureVerifierOptions{RequiredScopes: []string{"read", "write"}}, nil, []string{"api://app-id/read", "api://app-id/write"}, []string{"api://app-id/read", "api://app-id/write"}},
		{"arbitrary challenge scopes", providers.AzureVerifierOptions{RequiredScopes: []string{"read"}}, []string{"admin"}, []string{"api://app-id/read"}, []string{"api://app-id/admin"}},
		{"already prefixed", providers.AzureVerifierOptions{RequiredScopes: []string{"api://app-id/read"}}, nil, []string{"api://app-id/read"}, []string{"api://app-id/read"}},
		{"OIDC scopes", providers.AzureVerifierOptions{RequiredScopes: []string{"openid", "read"}}, nil, []string{"openid", "api://app-id/read"}, []string{"openid", "api://app-id/read"}},
		{"custom identifier URI", providers.AzureVerifierOptions{RequiredScopes: []string{"read"}, IdentifierURI: "api://notes"}, nil, []string{"api://notes/read"}, []string{"api://notes/read"}},
		{"none", providers.AzureVerifierOptions{}, nil, []string{}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := c.opts
			opts.ClientID, opts.TenantID, opts.Logger = "app-id", azureTenant, quiet
			verifier, err := providers.NewAzureJWTVerifier(opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := verifier.ScopesSupported(); !slices.Equal(got, c.supported) {
				t.Errorf("ScopesSupported = %v, want %v", got, c.supported)
			}
			if got := verifier.ChallengeScopes(c.required); !slices.Equal(got, c.challenge) {
				t.Errorf("ChallengeScopes = %v, want %v", got, c.challenge)
			}
		})
	}
}

func TestAzureJWTVerifierGovernmentCloud(t *testing.T) {
	t.Parallel()
	var asked string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.String()
		return nil, http.ErrHandlerTimeout
	})
	verifier, err := providers.NewAzureJWTVerifier(providers.AzureVerifierOptions{
		ClientID: "app-id", TenantID: azureTenant, BaseAuthority: "login.microsoftonline.us",
		HTTPClient: &http.Client{Transport: transport}, Logger: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = verify(verifier, newVendorIDP(t, "azure-tenant").Token(map[string]any{"iss": "x"}))
	if asked != "https://login.microsoftonline.us/"+azureTenant+"/discovery/v2.0/keys" {
		t.Errorf("JWKS fetched from %q", asked)
	}
}

// roundTripFunc is an http.RoundTripper made of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNewAzureJWTVerifierRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts providers.AzureVerifierOptions
		want string
	}{
		{"no client ID", providers.AzureVerifierOptions{TenantID: azureTenant}, "ClientID"},
		{"no tenant", providers.AzureVerifierOptions{ClientID: "app-id"}, "TenantID"},
		{"organizations", providers.AzureVerifierOptions{ClientID: "app-id", TenantID: "organizations"}, "AllowedTenants"},
		{"consumers", providers.AzureVerifierOptions{ClientID: "app-id", TenantID: "consumers"}, "AllowedTenants"},
		{"common", providers.AzureVerifierOptions{ClientID: "app-id", TenantID: "common"}, "AllowedTenants"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := providers.NewAzureJWTVerifier(c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}
