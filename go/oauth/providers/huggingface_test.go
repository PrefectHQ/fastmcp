package providers_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

const (
	hfUserinfo = "/oauth/userinfo"
	hfWhoami   = "/api/whoami-v2"
)

func hfVerifier(api *opaqueAPI, required ...string) *providers.HuggingFaceTokenVerifier {
	return providers.NewHuggingFaceTokenVerifier(providers.HuggingFaceVerifierOptions{RequiredScopes: required, HTTPClient: api.client(), Logger: quiet})
}

func TestHuggingFaceTokenVerifierScopes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		userinfo opaqueReply
		whoami   *opaqueReply
		required []string
		want     string
		scopes   string
		whoamis  int
	}{
		{"from userinfo", opaqueReply{200, `{"sub": "u1", "scope": "openid profile read-repos"}`}, nil, []string{"read-repos"}, "u1", "openid profile read-repos", 0},
		{"from whoami", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{200, `{"auth": {"accessToken": {"scopes": [{"name": "read-repos"}, "inference-api", ""]}}}`}, nil, "u1", "read-repos inference-api", 1},
		{"whoami scope string", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{200, `{"auth": {"accessToken": {"scope": "read-repos,manage-repos"}}}`}, nil, "u1", "read-repos manage-repos", 1},
		{"whoami top-level scopes", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{200, `{"scopes": ["email"]}`}, nil, "u1", "email", 1},
		{"merged without duplicates", opaqueReply{200, `{"sub": "u1", "scope": "openid"}`}, &opaqueReply{200, `{"scope": "openid email"}`}, []string{"email"}, "u1", "openid email", 1},
		{"defaults when none", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{200, `{"auth": {"accessToken": {}}}`}, nil, "u1", "openid profile", 1},
		{"defaults when whoami has no auth", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{200, `{"auth": "none"}`}, nil, "u1", "openid profile", 1},
		{"defaults when whoami refuses", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{404, ``}, nil, "u1", "openid profile", 1},
		{"missing required scope", opaqueReply{200, `{"sub": "u1", "scope": "openid"}`}, &opaqueReply{200, `{}`}, []string{"write-repos"}, "refused", "", 1},
		{"whoami unavailable", opaqueReply{200, `{"sub": "u1"}`}, &opaqueReply{503, ``}, nil, "error: providers: Hugging Face token verification unavailable: HTTP 503", "", 1},
		{"401", opaqueReply{401, ``}, nil, nil, "refused", "", 0},
		{"500", opaqueReply{500, ``}, nil, nil, "error: providers: Hugging Face token verification unavailable: HTTP 500", "", 0},
		{"no sub", opaqueReply{200, `{"name": "Alice", "scope": "openid"}`}, nil, nil, "refused", "", 0},
		{"empty sub", opaqueReply{200, `{"sub": "", "scope": "openid"}`}, nil, nil, "refused", "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			replies := map[string]opaqueReply{hfUserinfo: c.userinfo}
			if c.whoami != nil {
				replies[hfWhoami] = *c.whoami
			}
			api := newOpaqueAPI(t, replies)
			verified, err := hfVerifier(api, c.required...).VerifyToken(t.Context(), "hf_token")
			if got := verify(hfVerifier(api, c.required...), "hf_token"); got != c.want {
				t.Fatalf("verify = %q, want %q", got, c.want)
			}
			if err == nil && strings.Join(verified.Scopes, " ") != c.scopes {
				t.Errorf("scopes = %q, want %q", verified.Scopes, c.scopes)
			}
			if got := len(api.requests(hfWhoami)); got != 2*c.whoamis {
				t.Errorf("whoami requests = %d, want %d", got, 2*c.whoamis)
			}
		})
	}
}

func TestHuggingFaceTokenVerifierClaims(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, userinfo, username string
		whoami                   bool
	}{
		{"preferred username", `{"sub": 42, "preferred_username": "alice", "nickname": "al", "name": "Alice", "scope": "openid"}`, "alice", false},
		{"nickname", `{"sub": 42, "nickname": "al", "name": "Alice", "scope": "openid"}`, "al", false},
		{"name", `{"sub": 42, "name": "Alice"}`, "Alice", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			api := newOpaqueAPI(t, map[string]opaqueReply{hfUserinfo: {200, c.userinfo}, hfWhoami: {200, `{"name": "alice"}`}})
			verified, err := hfVerifier(api).VerifyToken(t.Context(), "hf_token")
			if err != nil {
				t.Fatal(err)
			}
			if verified.Subject != "42" || verified.ClientID != "42" || verified.Claims["sub"] != "42" || verified.Claims["preferred_username"] != c.username || (verified.Claims["huggingface_whoami"] != nil) != c.whoami {
				t.Errorf("verified = %+v", verified)
			}
			seen := api.requests(hfUserinfo)
			if len(seen) != 1 || seen[0].authorization != "Bearer hf_token" || seen[0].userAgent != "FastMCP-HuggingFace-OAuth" {
				t.Errorf("userinfo requests = %+v", seen)
			}
		})
	}
}

func TestHuggingFaceNeedsAClientID(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.UpstreamClientID = ""
	if _, err := providers.NewHuggingFace(providers.HuggingFaceOptions{Proxy: opts}); err == nil || !strings.Contains(err.Error(), "UpstreamClientID") {
		t.Errorf("err = %v", err)
	}
}

func TestHuggingFaceDefaults(t *testing.T) {
	t.Parallel()
	proxy, err := providers.NewHuggingFace(providers.HuggingFaceOptions{Proxy: proxyOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"openid", "profile"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != "https://huggingface.co/oauth/authorize" {
		t.Errorf("upstream = %s", got)
	}
	metadata := s.getJSON("/.well-known/oauth-authorization-server")
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, []string{"openid", "profile"}) {
		t.Errorf("scopes_supported = %v", got)
	}
}

func TestHuggingFaceValidScopes(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.ValidScopes = []string{"openid", "profile", "inference-api"}
	proxy, err := providers.NewHuggingFace(providers.HuggingFaceOptions{Proxy: opts, RequiredScopes: []string{"openid"}})
	if err != nil {
		t.Fatal(err)
	}
	metadata := newRouteServer(t, proxy).getJSON("/.well-known/oauth-authorization-server")
	if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, opts.ValidScopes) || !slices.Equal(proxy.RequiredScopes(), []string{"openid"}) {
		t.Errorf("scopes_supported = %v, required = %v", got, proxy.RequiredScopes())
	}
}

// TestHuggingFaceLogin runs a public PKCE app's login, which
// authenticates to the token endpoint with its client ID alone, and
// checks the scopes Hugging Face granted in its token response.
func TestHuggingFaceLogin(t *testing.T) {
	t.Parallel()
	cases := []struct{ granted, want string }{
		{"openid profile inference-api", "u1"},
		{"openid", "refused"},
	}
	for _, c := range cases {
		t.Run(c.granted, func(t *testing.T) {
			t.Parallel()
			hub := newVendorIDP(t, "huggingface")
			hub.RequireClient("upstream-client", "")
			hub.SetTokenOptions(authtest.TokenOptions{Scope: c.granted})
			hub.Handle(hfUserinfo, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"sub": "u1", "preferred_username": "alice"}`))
			}))
			hub.Handle(hfWhoami, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"name": "alice"}`))
			}))
			opts := proxyOptions()
			opts.UpstreamClientSecret = ""
			opts.UpstreamAuthorizationEndpoint, _ = hub.Doc["authorization_endpoint"].(string)
			opts.UpstreamTokenEndpoint, _ = hub.Doc["token_endpoint"].(string)
			proxy, err := providers.NewHuggingFace(providers.HuggingFaceOptions{
				Proxy:          opts,
				RequiredScopes: []string{"openid", "inference-api"},
				Verifier: providers.HuggingFaceVerifierOptions{HTTPClient: &http.Client{Transport: opaqueRewrite(func(u *url.URL) {
					moved, _ := url.Parse(hub.URL(u.String()))
					*u = *moved
				})}},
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
