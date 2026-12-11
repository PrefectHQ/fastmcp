package oauth_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// azureCommon is Azure's multi-tenant issuer, which its /common
// discovery document names.
const azureCommon = "https://login.microsoftonline.com/{tenantid}/v2.0"

// multiTenantOptions are an OIDC proxy's options for an IDP whose
// discovery document, fetched from Azure's /common URL, names the
// multi-tenant issuer.
func multiTenantOptions(t *testing.T) (*authtest.IDP, oauth.OIDCProxyOptions) {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	opts := oidcProxyOptions(idp)
	opts.ConfigURL, opts.Discovery = servedAs(t, "https://login.microsoftonline.com/common/v2.0", mustJSON(t, map[string]any{
		"issuer":                                azureCommon,
		"authorization_endpoint":                idp.AuthorizeURL(),
		"token_endpoint":                        idp.TokenURL(),
		"jwks_uri":                              idp.JWKSURI(),
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	}))
	return idp, opts
}

// The default verifier would compare the template literally and refuse
// every tenant's tokens, so the proxy is refused at once.
func TestNewOIDCProxyRefusesAMultiTenantIssuerWithoutTenants(t *testing.T) {
	t.Parallel()
	_, opts := multiTenantOptions(t)
	_, err := oauth.NewOIDCProxy(t.Context(), opts)
	if err == nil || !strings.Contains(err.Error(), "NewTokenVerifier") {
		t.Errorf("NewOIDCProxy = %v, want an error naming NewTokenVerifier", err)
	}
}

func TestMultiTenantProxyAcceptsTheTenantsItNames(t *testing.T) {
	t.Parallel()
	const tenant = "https://login.microsoftonline.com/contoso-tenant-id/v2.0"
	idp, opts := multiTenantOptions(t)
	var verifier oauth.TokenVerifier
	opts.NewTokenVerifier = func(_ *oauth.OIDCConfiguration, jwtOpts auth.JWTOptions) (oauth.TokenVerifier, error) {
		jwtOpts.Issuer = []string{tenant}
		v, err := auth.NewJWTVerifier(jwtOpts)
		verifier = v
		return v, err
	}
	if _, err := oauth.NewOIDCProxy(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{tenant: "alice", "https://login.microsoftonline.com/other-tenant/v2.0": "refused"}
	for issuer, want := range cases {
		token := idp.Token(map[string]any{"iss": issuer, "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})
		got := "refused"
		if verified, err := verifier.VerifyToken(context.Background(), token); err == nil {
			got = verified.Subject
		}
		if got != want {
			t.Errorf("a token from %s: %s, want %s", issuer, got, want)
		}
	}
}
