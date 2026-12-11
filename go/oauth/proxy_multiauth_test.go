package oauth_test

import (
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// A proxy builds its token issuer when its routes are built, so as one of
// MultiAuth's verifiers it verifies tokens only once MultiAuth.Routes has
// built them, as the server does before it serves.
func TestProxyAsAMultiAuthVerifier(t *testing.T) {
	t.Parallel()
	f := newProxyFixture(t)
	_, tokens := f.login()
	// A second proxy over the same store and key, whose routes only
	// MultiAuth builds.
	verifier, err := oauth.NewProxy(proxyOptions(f))
	if err != nil {
		t.Fatal(err)
	}
	multi, err := auth.NewMultiAuth(auth.MultiAuthOptions{
		BaseURL:   "http://localhost:8000",
		Verifiers: []auth.Source{{ID: "people", Verifier: verifier}},
	})
	if err != nil {
		t.Fatal(err)
	}
	multi.Routes("/mcp")
	verified, err := multi.VerifyToken(t.Context(), tokens.AccessToken)
	if err != nil || verified.Subject != "alice" {
		t.Errorf("verify = %+v, %v", verified, err)
	}
}
