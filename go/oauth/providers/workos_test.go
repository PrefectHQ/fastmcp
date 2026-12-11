package providers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func workosVerifier(t *testing.T, api *opaqueAPI, required ...string) *providers.WorkOSTokenVerifier {
	t.Helper()
	v, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{AuthKitDomain: api.URL + "/", RequiredScopes: required, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWorkOSTokenVerifierVerdicts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		reply    opaqueReply
		required []string
		want     string
		scopes   []string
	}{
		{"valid", opaqueReply{200, `{"sub": "user_123", "scope": "openid profile read:secrets"}`}, []string{"read:secrets"}, "user_123", []string{"openid", "profile", "read:secrets"}},
		{"missing scope", opaqueReply{200, `{"sub": "user_123", "scope": "openid profile"}`}, []string{"read:secrets"}, "refused", nil},
		{"scopes list", opaqueReply{200, `{"sub": "user_123", "scopes": ["a", " b ", ""]}`}, nil, "user_123", []string{"a", "b"}},
		{"empty scope falls to scopes", opaqueReply{200, `{"sub": "user_123", "scope": "", "scopes": "a,b"}`}, nil, "user_123", []string{"a", "b"}},
		{"JSON array string", opaqueReply{200, `{"sub": "user_123", "scope": "[\"a\", \"b\"]"}`}, nil, "user_123", []string{"a", "b"}},
		{"bad JSON array string", opaqueReply{200, `{"sub": "user_123", "scope": "[a b"}`}, nil, "user_123", []string{"[a", "b"}},
		{"no scopes", opaqueReply{200, `{"sub": "user_123"}`}, nil, "user_123", nil},
		{"false scope falls to scopes", opaqueReply{200, `{"sub": "user_123", "scope": false, "scopes": "a"}`}, nil, "user_123", []string{"a"}},
		{"zero scope falls to scopes", opaqueReply{200, `{"sub": "user_123", "scope": 0, "scopes": "a"}`}, nil, "user_123", []string{"a"}},
		{"empty list falls to scopes", opaqueReply{200, `{"sub": "user_123", "scope": [], "scopes": "a"}`}, nil, "user_123", []string{"a"}},
		{"empty object falls to scopes", opaqueReply{200, `{"sub": "user_123", "scope": {}, "scopes": "a"}`}, nil, "user_123", []string{"a"}},
		{"scope that is not a list or string", opaqueReply{200, `{"sub": "user_123", "scope": true}`}, nil, "user_123", []string{}},
		{"no sub", opaqueReply{200, `{"email": "a@example.com"}`}, nil, "", nil},
		{"401", opaqueReply{401, ``}, nil, "refused", nil},
		{"403", opaqueReply{403, ``}, nil, "refused", nil},
		{"500", opaqueReply{500, ``}, nil, "error: providers: WorkOS token verification unavailable: HTTP 500", nil},
		{"429", opaqueReply{429, ``}, nil, "error: providers: WorkOS token verification unavailable: HTTP 429", nil},
		{"not JSON", opaqueReply{200, `<html>`}, nil, "error: providers: WorkOS token verification unavailable: an invalid response", nil},
		{"not an object", opaqueReply{200, `["a"]`}, nil, "error: providers: WorkOS token verification unavailable: an invalid response", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			api := newOpaqueAPI(t, map[string]opaqueReply{workosUserinfo: c.reply})
			v := workosVerifier(t, api, c.required...)
			if got := verify(v, "workos-token"); got != c.want {
				t.Fatalf("verify = %q, want %q", got, c.want)
			}
			if verified, err := v.VerifyToken(t.Context(), "workos-token"); err == nil && strings.Join(verified.Scopes, " ") != strings.Join(c.scopes, " ") {
				t.Errorf("scopes = %q, want %q", verified.Scopes, c.scopes)
			}
		})
	}
}

func TestWorkOSTokenVerifierClaims(t *testing.T) {
	t.Parallel()
	api := newOpaqueAPI(t, map[string]opaqueReply{workosUserinfo: {200, `{"sub": "user_123", "email": "leroy@example.com", "email_verified": true, "name": "Leroy Jenkins", "given_name": "Leroy", "family_name": "Jenkins"}`}})
	verified, err := workosVerifier(t, api).VerifyToken(t.Context(), "workos-token")
	if err != nil {
		t.Fatal(err)
	}
	if verified.ClientID != "user_123" || verified.Claims["email"] != "leroy@example.com" || verified.Claims["given_name"] != "Leroy" || verified.Claims["email_verified"] != true {
		t.Errorf("verified = %+v", verified)
	}
	seen := api.requests(workosUserinfo)
	if len(seen) != 1 || seen[0].authorization != "Bearer workos-token" || seen[0].userAgent != "FastMCP-WorkOS-OAuth" {
		t.Errorf("requests = %+v", seen)
	}
}

func TestWorkOSTokenVerifierWithoutSubIsUnknownClient(t *testing.T) {
	t.Parallel()
	api := newOpaqueAPI(t, map[string]opaqueReply{workosUserinfo: {200, `{"email": "a@example.com"}`}})
	verified, err := workosVerifier(t, api).VerifyToken(t.Context(), "workos-token")
	if err != nil || verified.ClientID != "unknown" {
		t.Errorf("verified = %+v, %v", verified, err)
	}
}

func TestWorkOSTokenVerifierTransportFailure(t *testing.T) {
	t.Parallel()
	v, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{AuthKitDomain: "https://example.authkit.app", HTTPClient: refusingClient, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	if got := verify(v, "workos-token"); got != "error: providers: WorkOS token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

func TestWorkOSNeedsAnAuthKitDomain(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewWorkOSTokenVerifier(providers.WorkOSVerifierOptions{}); err == nil || !strings.Contains(err.Error(), "AuthKitDomain") {
		t.Errorf("NewWorkOSTokenVerifier err = %v", err)
	}
	if _, err := providers.NewWorkOS(providers.WorkOSOptions{Proxy: proxyOptions()}); err == nil || !strings.Contains(err.Error(), "AuthKitDomain") {
		t.Errorf("NewWorkOS err = %v", err)
	}
}

func TestWorkOSEndpoints(t *testing.T) {
	t.Parallel()
	cases := []struct{ domain, want string }{
		{"test.authkit.app", "https://test.authkit.app/oauth2/authorize"},
		{"https://test.authkit.app/", "https://test.authkit.app/oauth2/authorize"},
		{"http://localhost:9000", "http://localhost:9000/oauth2/authorize"},
	}
	for _, c := range cases {
		t.Run(c.domain, func(t *testing.T) {
			t.Parallel()
			proxy, err := providers.NewWorkOS(providers.WorkOSOptions{AuthKitDomain: c.domain, Proxy: proxyOptions()})
			if err != nil {
				t.Fatal(err)
			}
			_, upstream := newRouteServer(t, proxy).upstreamAuthorize(nil)
			if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != c.want {
				t.Errorf("upstream = %s, want %s", got, c.want)
			}
		})
	}
}

func TestWorkOSScopes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name               string
		required, valid    []string
		wantRequired, want []string
	}{
		{"none by default", nil, nil, []string{}, []string{}},
		{"advertised scopes follow the required ones", []string{"openid", "profile", "email"}, nil, []string{"openid", "profile", "email"}, []string{"openid", "profile", "email"}},
		{"valid scopes", []string{"openid"}, []string{"openid", "email"}, []string{"openid"}, []string{"openid", "email"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := proxyOptions()
			opts.ValidScopes = c.valid
			proxy, err := providers.NewWorkOS(providers.WorkOSOptions{AuthKitDomain: "test.authkit.app", Proxy: opts, RequiredScopes: c.required})
			if err != nil {
				t.Fatal(err)
			}
			if got := proxy.RequiredScopes(); !slices.Equal(got, c.wantRequired) || got == nil {
				t.Errorf("RequiredScopes = %#v, want %v", got, c.wantRequired)
			}
			metadata := newRouteServer(t, proxy).getJSON("/.well-known/oauth-authorization-server")
			if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, c.want) {
				t.Errorf("scopes_supported = %v, want %v", got, c.want)
			}
		})
	}
}

func TestWorkOSForwardsExtraAuthorizeParams(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.ExtraAuthorizeParams = map[string]string{"scope": "openid profile email offline_access"}
	proxy, err := providers.NewWorkOS(providers.WorkOSOptions{AuthKitDomain: "test.authkit.app", Proxy: opts})
	if err != nil {
		t.Fatal(err)
	}
	_, upstream := newRouteServer(t, proxy).upstreamAuthorize(nil)
	if got := upstream.Query().Get("scope"); got != "openid profile email offline_access" {
		t.Errorf("scope = %q", got)
	}
}

// TestWorkOSRequiredScopesHoldOnGrantedScopes checks the scopes WorkOS
// granted in its token response, since its userinfo lists none.
func TestWorkOSRequiredScopesHoldOnGrantedScopes(t *testing.T) {
	t.Parallel()
	cases := []struct{ granted, want string }{
		{"openid profile email", "user_123"},
		{"openid profile", "refused"},
	}
	for _, c := range cases {
		t.Run(c.granted, func(t *testing.T) {
			t.Parallel()
			idp := authtest.New()
			t.Cleanup(idp.Close)
			idp.SetTokenOptions(authtest.TokenOptions{Scope: c.granted})
			api := newOpaqueAPI(t, map[string]opaqueReply{workosUserinfo: {200, `{"sub": "user_123", "email": "leroy@example.com"}`}})
			opts := proxyOptions()
			opts.UpstreamAuthorizationEndpoint = idp.AuthorizeURL()
			opts.UpstreamTokenEndpoint = idp.TokenURL()
			proxy, err := providers.NewWorkOS(providers.WorkOSOptions{
				AuthKitDomain:  api.URL,
				Proxy:          opts,
				RequiredScopes: []string{"openid", "profile", "email"},
			})
			if err != nil {
				t.Fatal(err)
			}
			tokens := newRouteServer(t, proxy).login(nil)
			if got := verify(proxy, tokens.AccessToken); got != c.want {
				t.Errorf("verify = %q, want %q (%s)", got, c.want, tokens.raw)
			}
		})
	}
}

// TestProxyRestProvidersKeepProxyOptions checks that the providers pass
// options they do not set, such as the identity assertion grant, through
// to the proxy.
func TestProxyRestProvidersKeepProxyOptions(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.IdentityAssertion = &oauth.IdentityAssertion{TrustedIssuers: []string{"https://idp.example.com"}}
	cases := []struct {
		name string
		new  func() (*oauth.Proxy, error)
	}{
		{"WorkOS", func() (*oauth.Proxy, error) {
			return providers.NewWorkOS(providers.WorkOSOptions{AuthKitDomain: "test.authkit.app", Proxy: opts})
		}},
		{"Clerk", func() (*oauth.Proxy, error) {
			return providers.NewClerk(providers.ClerkOptions{Domain: "clerk.example.com", Proxy: opts})
		}},
		{"HuggingFace", func() (*oauth.Proxy, error) {
			return providers.NewHuggingFace(providers.HuggingFaceOptions{Proxy: opts})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			proxy, err := c.new()
			if err != nil {
				t.Fatal(err)
			}
			metadata := newRouteServer(t, proxy).getJSON("/.well-known/oauth-authorization-server")
			if got := anyStrings(metadata["grant_types_supported"]); !slices.Contains(got, "urn:ietf:params:oauth:grant-type:jwt-bearer") {
				t.Errorf("grant_types_supported = %v", got)
			}
		})
	}
}
