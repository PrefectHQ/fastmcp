package providers_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// awsCognitoPool is the user pool of testdata/aws.json.
const awsCognitoPool = "https://cognito-idp.us-east-1.amazonaws.com/us-east-1_XXXXXXXXX"

// awsCognitoProxy is a proxy in front of pool, with mutate applied to its
// options.
func awsCognitoProxy(t *testing.T, pool *vendorIDP, mutate ...func(*providers.AWSCognitoOptions)) *oauth.OIDCProxy {
	t.Helper()
	opts := providers.AWSCognitoOptions{
		UserPoolID: "us-east-1_XXXXXXXXX",
		Region:     "us-east-1",
		ConfigURL:  pool.URL(awsCognitoPool + "/.well-known/openid-configuration"),
		Proxy:      proxyOptions(),
	}
	for _, m := range mutate {
		m(&opts)
	}
	proxy, err := providers.NewAWSCognito(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func TestAWSCognitoDefaults(t *testing.T) {
	t.Parallel()
	pool := newVendorIDP(t, "aws")
	proxy := awsCognitoProxy(t, pool)
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"openid"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	_, upstream := newRouteServer(t, proxy).upstreamAuthorize(nil)
	want := pool.URL("https://example-domain.auth.us-east-1.amazoncognito.com/oauth2/authorize")
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != want {
		t.Errorf("upstream = %s, want %s", got, want)
	}
}

// awsCognitoURLRecorder fails every request, and keeps the URL of the
// last.
type awsCognitoURLRecorder struct{ url string }

func (r *awsCognitoURLRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.url = req.URL.String()
	return nil, errors.New("offline")
}

func TestAWSCognitoDiscoveryURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		region string
		want   string
	}{
		{"default region", "", "https://cognito-idp.eu-central-1.amazonaws.com/pool_1/.well-known/openid-configuration"},
		{"region", "us-west-2", "https://cognito-idp.us-west-2.amazonaws.com/pool_1/.well-known/openid-configuration"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			recorder := &awsCognitoURLRecorder{}
			_, err := providers.NewAWSCognito(t.Context(), providers.AWSCognitoOptions{
				UserPoolID: "pool_1",
				Region:     c.region,
				Discovery:  oauth.DiscoveryOptions{HTTPClient: &http.Client{Transport: recorder}},
				Proxy:      proxyOptions(),
			})
			if err == nil || recorder.url != c.want {
				t.Errorf("fetched %q (%v), want %q", recorder.url, err, c.want)
			}
		})
	}
}

func TestAWSCognitoNeedsAUserPool(t *testing.T) {
	t.Parallel()
	_, err := providers.NewAWSCognito(t.Context(), providers.AWSCognitoOptions{Proxy: proxyOptions()})
	if err == nil || !strings.Contains(err.Error(), "UserPoolID") {
		t.Errorf("err = %v", err)
	}
}

func TestAWSCognitoLogin(t *testing.T) {
	t.Parallel()
	pool := newVendorIDP(t, "aws")
	pool.SetTokenOptions(authtest.TokenOptions{Scope: "openid email", Claims: map[string]any{"username": "alice", "cognito:groups": []string{"admins"}}})
	proxy := awsCognitoProxy(t, pool)
	tokens := newRouteServer(t, proxy).login(nil)
	verified, err := proxy.VerifyToken(t.Context(), tokens.AccessToken)
	if err != nil {
		t.Fatalf("verify = %v (%s)", err, tokens.raw)
	}
	if verified.Subject != "alice" || verified.ClientID != "upstream-client" {
		t.Errorf("verified = %+v", verified)
	}
}

func TestAWSCognitoVerifiesTheAppClient(t *testing.T) {
	t.Parallel()
	pool := newVendorIDP(t, "aws")
	verifier, err := providers.NewAWSCognitoTokenVerifier(providers.AWSCognitoVerifierOptions{
		JWT:       auth.JWTOptions{JWKSURI: pool.JWKSURI(), Issuer: []string{pool.Issuer}, RequiredScopes: []string{"openid"}},
		ClientIDs: []string{"upstream-client"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"the app client", map[string]any{"client_id": "upstream-client", "scope": "openid"}, "alice"},
		{"another app client", map[string]any{"client_id": "other-client", "scope": "openid"}, "refused"},
		{"no client_id", map[string]any{"scope": "openid"}, "refused"},
		{"another pool", map[string]any{"iss": pool.Issuer + "x", "client_id": "upstream-client", "scope": "openid"}, "refused"},
		{"no openid", map[string]any{"client_id": "upstream-client", "scope": "email"}, "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := verify(verifier, pool.Token(c.claims)); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAWSCognitoProxyRefusesAnotherAppClientsTokens(t *testing.T) {
	t.Parallel()
	pool := newVendorIDP(t, "aws")
	pool.SetTokenOptions(authtest.TokenOptions{Scope: "openid", Claims: map[string]any{"client_id": "other-client"}})
	proxy := awsCognitoProxy(t, pool)
	tokens := newRouteServer(t, proxy).login(nil)
	if got := verify(proxy, tokens.AccessToken); got != "refused" {
		t.Errorf("verify = %q", got)
	}
}

func TestAWSCognitoTokenVerifierKeepsCognitoClaims(t *testing.T) {
	t.Parallel()
	pool := newVendorIDP(t, "aws")
	cases := []struct {
		name      string
		clientIDs []string
		claims    map[string]any
		want      map[string]any
	}{
		{
			"groups",
			[]string{"app"},
			map[string]any{"client_id": "app", "username": "alice", "cognito:groups": []any{"admins"}, "email": "a@example.com"},
			map[string]any{"sub": "alice", "username": "alice", "cognito:groups": []any{"admins"}},
		},
		{
			"no groups, any app client", nil,
			map[string]any{"client_id": "other", "username": "alice", "token_use": "access"},
			map[string]any{"sub": "alice", "username": "alice", "cognito:groups": []any{}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			verifier, err := providers.NewAWSCognitoTokenVerifier(providers.AWSCognitoVerifierOptions{
				JWT:       auth.JWTOptions{JWKSURI: pool.JWKSURI(), Issuer: []string{pool.Issuer}, Audience: []string{"ignored"}, Logger: quiet},
				ClientIDs: c.clientIDs,
			})
			if err != nil {
				t.Fatal(err)
			}
			verified, err := verifier.VerifyToken(t.Context(), pool.Token(c.claims))
			if err != nil {
				t.Fatal(err)
			}
			if !awsCognitoSameClaims(verified.Claims, c.want) {
				t.Errorf("claims = %v, want %v", verified.Claims, c.want)
			}
		})
	}
}

// awsCognitoSameClaims compares claims as JSON decodes them.
func awsCognitoSameClaims(got, want map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for k, w := range want {
		g := got[k]
		gl, gIsList := g.([]any)
		wl, wIsList := w.([]any)
		if gIsList != wIsList || (gIsList && !slices.Equal(gl, wl)) || (!gIsList && g != w) {
			return false
		}
	}
	return true
}

func TestAWSCognitoTokenVerifierRefusesBadOptions(t *testing.T) {
	t.Parallel()
	_, err := providers.NewAWSCognitoTokenVerifier(providers.AWSCognitoVerifierOptions{})
	if err == nil {
		t.Error("NewAWSCognitoTokenVerifier took no key")
	}
}

func TestAWSCognitoKeepsACustomVerifier(t *testing.T) {
	t.Parallel()
	pool := newVendorIDP(t, "aws")
	custom, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: pool.JWKSURI(), Issuer: []string{pool.Issuer}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	proxy := awsCognitoProxy(t, pool, func(o *providers.AWSCognitoOptions) { o.Proxy.TokenVerifier = custom })
	if got := proxy.RequiredScopes(); len(got) != 0 {
		t.Errorf("RequiredScopes = %v, want the custom verifier's none", got)
	}
}

func TestAWSCognitoRefusesADocumentWithoutAnIssuer(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"authorization_endpoint": "https://pool.example/authorize", "token_endpoint": "https://pool.example/token", "jwks_uri": "https://pool.example/jwks"}`))
	}))
	t.Cleanup(srv.Close)
	_, err := providers.NewAWSCognito(t.Context(), providers.AWSCognitoOptions{
		ConfigURL: srv.URL + "/.well-known/openid-configuration",
		Discovery: oauth.DiscoveryOptions{SkipStrictChecks: true},
		Proxy:     proxyOptions(),
	})
	if err == nil || !strings.Contains(err.Error(), "names no issuer") {
		t.Errorf("err = %v", err)
	}
}

var _ fastmcp.AuthProvider = (*providers.AWSCognitoTokenVerifier)(nil)
