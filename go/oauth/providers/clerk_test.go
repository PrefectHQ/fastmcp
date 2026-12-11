package providers_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

const (
	clerkInfo     = "/oauth/token_info"
	clerkUserinfo = "/oauth/userinfo"
	clerkDomain   = "saving-primate-16.clerk.accounts.dev"
	clerkActive   = `{"active": true, "sub": "user_1", "aud": "clerk-client", "scope": "openid email profile", "exp": 4102444800}`
	clerkProfile  = `{"sub": "user_1", "email": "a@example.com", "name": "Alice", "iss": "https://clerk.example.com"}`
)

func clerkVerifier(t *testing.T, api *opaqueAPI, mutate ...func(*providers.ClerkVerifierOptions)) *providers.ClerkTokenVerifier {
	t.Helper()
	opts := providers.ClerkVerifierOptions{Domain: clerkDomain, ClientID: "clerk-client", ClientSecret: "clerk-secret", HTTPClient: api.client(), Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	v, err := providers.NewClerkTokenVerifier(opts)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func clerkRequire(scopes ...string) func(*providers.ClerkVerifierOptions) {
	return func(o *providers.ClerkVerifierOptions) { o.RequiredScopes = scopes }
}

func clerkClient(id, secret string) func(*providers.ClerkVerifierOptions) {
	return func(o *providers.ClerkVerifierOptions) { o.ClientID, o.ClientSecret = id, secret }
}

func TestClerkTokenVerifierVerdicts(t *testing.T) {
	t.Parallel()
	profile := opaqueReply{200, clerkProfile}
	cases := []struct {
		name     string
		info     opaqueReply
		userinfo opaqueReply
		mutate   []func(*providers.ClerkVerifierOptions)
		want     string
	}{
		{"valid", opaqueReply{200, clerkActive}, profile, []func(*providers.ClerkVerifierOptions){clerkRequire("openid", "email")}, "user_1"},
		{"introspection 401", opaqueReply{401, `{"error": "invalid_client"}`}, profile, nil, "refused"},
		{"introspection 500", opaqueReply{500, ``}, profile, nil, "error: providers: Clerk token verification unavailable: HTTP 500"},
		{"introspection not JSON", opaqueReply{200, `nope`}, profile, nil, "error: providers: Clerk token verification unavailable: an invalid response"},
		{"inactive", opaqueReply{200, `{"active": false, "sub": "user_1", "aud": "clerk-client"}`}, profile, nil, "refused"},
		{"no active", opaqueReply{200, `{"sub": "user_1", "aud": "clerk-client"}`}, profile, nil, "refused"},
		{"active as a string", opaqueReply{200, `{"active": "true", "sub": "user_1", "aud": "clerk-client"}`}, profile, nil, "refused"},
		{"required scopes without scope", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": "clerk-client"}`}, profile, []func(*providers.ClerkVerifierOptions){clerkRequire("openid")}, "refused"},
		{"required scopes with empty scope", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": "clerk-client", "scope": ""}`}, profile, []func(*providers.ClerkVerifierOptions){clerkRequire("openid")}, "refused"},
		{"required scope missing", opaqueReply{200, clerkActive}, profile, []func(*providers.ClerkVerifierOptions){clerkRequire("private_metadata")}, "refused"},
		{"scope not a string", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": "clerk-client", "scope": ["openid"]}`}, profile, nil, "refused"},
		{"no required scopes accepts any", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": "clerk-client"}`}, profile, nil, "user_1"},
		{"audience mismatch", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": "other"}`}, profile, nil, "refused"},
		{"audience missing", opaqueReply{200, `{"active": true, "sub": "user_1"}`}, profile, nil, "refused"},
		{"audience as a list", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": ["clerk-client"]}`}, profile, nil, "refused"},
		{"audience from client_id", opaqueReply{200, `{"active": true, "sub": "user_1", "client_id": "clerk-client"}`}, profile, nil, "user_1"},
		{"audience not checked without a client ID", opaqueReply{200, `{"active": true, "sub": "user_1", "aud": "other"}`}, profile, []func(*providers.ClerkVerifierOptions){clerkClient("", "")}, "user_1"},
		{"sub from userinfo", opaqueReply{200, `{"active": true, "aud": "clerk-client"}`}, profile, nil, "user_1"},
		{"no sub", opaqueReply{200, `{"active": true, "aud": "clerk-client"}`}, opaqueReply{200, `{}`}, nil, "refused"},
		{"userinfo failure is not fatal", opaqueReply{200, clerkActive}, opaqueReply{500, ``}, nil, "user_1"},
		{"userinfo not JSON is not fatal", opaqueReply{200, clerkActive}, opaqueReply{200, `nope`}, nil, "user_1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			api := newOpaqueAPI(t, map[string]opaqueReply{clerkInfo: c.info, clerkUserinfo: c.userinfo})
			if got := verify(clerkVerifier(t, api, c.mutate...), "clerk-token"); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestClerkTokenVerifierDomainForms(t *testing.T) {
	t.Parallel()
	for _, domain := range []string{clerkDomain, clerkDomain + "/", "https://" + clerkDomain, "https://" + clerkDomain + "/", "http://" + clerkDomain} {
		t.Run(domain, func(t *testing.T) {
			t.Parallel()
			var hosts []string
			api := newOpaqueAPI(t, map[string]opaqueReply{clerkInfo: {200, clerkActive}, clerkUserinfo: {200, clerkProfile}})
			client := &http.Client{Transport: opaqueRewrite(func(u *url.URL) {
				hosts = append(hosts, u.Scheme+"://"+u.Host)
				api.rewrite(u)
			})}
			v := clerkVerifier(t, api, func(o *providers.ClerkVerifierOptions) { o.Domain, o.HTTPClient = domain, client })
			if got := verify(v, "clerk-token"); got != "user_1" || !slices.Equal(hosts, []string{"https://" + clerkDomain, "https://" + clerkDomain}) {
				t.Errorf("verify = %q, hosts = %v", got, hosts)
			}
		})
	}
}

func TestClerkTokenVerifierClaims(t *testing.T) {
	t.Parallel()
	api := newOpaqueAPI(t, map[string]opaqueReply{clerkInfo: {200, clerkActive}, clerkUserinfo: {200, clerkProfile}})
	verified, err := clerkVerifier(t, api).VerifyToken(t.Context(), "clerk-token")
	if err != nil {
		t.Fatal(err)
	}
	if verified.ClientID != "clerk-client" || !verified.ExpiresAt.Equal(time.Unix(4102444800, 0)) || strings.Join(verified.Scopes, " ") != "openid email profile" {
		t.Errorf("verified = %+v", verified)
	}
	if verified.Claims["email"] != "a@example.com" || verified.Claims["iss"] != "https://clerk.example.com" || verified.Claims["aud"] != "clerk-client" || verified.Claims["clerk_user_data"] == nil {
		t.Errorf("claims = %v", verified.Claims)
	}
	userinfo := api.requests(clerkUserinfo)
	if len(userinfo) != 1 || userinfo[0].authorization != "Bearer clerk-token" || userinfo[0].userAgent != "FastMCP-Clerk-OAuth" {
		t.Errorf("userinfo requests = %+v", userinfo)
	}
}

func TestClerkTokenVerifierWithoutUserinfo(t *testing.T) {
	t.Parallel()
	api := newOpaqueAPI(t, map[string]opaqueReply{clerkInfo: {200, `{"active": true, "sub": "user_1"}`}})
	verified, err := clerkVerifier(t, api, clerkClient("", "")).VerifyToken(t.Context(), "clerk-token")
	if err != nil {
		t.Fatal(err)
	}
	if verified.ClientID != "user_1" || verified.Claims["clerk_user_data"] != nil || !verified.ExpiresAt.IsZero() {
		t.Errorf("verified = %+v", verified)
	}
}

func TestClerkTokenVerifierExpiry(t *testing.T) {
	t.Parallel()
	cases := []struct {
		exp  string
		want time.Time
	}{
		{`1700000000.9`, time.Unix(1700000000, 0)},
		{`"1700000000"`, time.Unix(1700000000, 0)},
		{`"soon"`, time.Time{}},
		{`null`, time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.exp, func(t *testing.T) {
			t.Parallel()
			api := newOpaqueAPI(t, map[string]opaqueReply{clerkInfo: {200, `{"active": true, "sub": "user_1", "aud": "clerk-client", "exp": ` + c.exp + `}`}})
			verified, err := clerkVerifier(t, api).VerifyToken(t.Context(), "clerk-token")
			if err != nil || !verified.ExpiresAt.Equal(c.want) {
				t.Errorf("ExpiresAt = %v, %v, want %v", verified.ExpiresAt, err, c.want)
			}
		})
	}
}

func TestClerkTokenVerifierIntrospectionCredentials(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, id, secret       string
		basicID, basic, formID string
	}{
		{"client secret basic", "clerk-client", "clerk-secret", "clerk-client", "clerk-secret", ""},
		{"client ID in the form", "clerk-client", "", "", "", "clerk-client"},
		{"neither", "", "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			api := newOpaqueAPI(t, map[string]opaqueReply{clerkInfo: {200, `{"active": true, "sub": "user_1", "aud": "clerk-client"}`}})
			_ = verify(clerkVerifier(t, api, clerkClient(c.id, c.secret)), "clerk-token")
			seen := api.requests(clerkInfo)
			if len(seen) != 1 || seen[0].basicID != c.basicID || seen[0].basicSecret != c.basic || seen[0].form.Get("client_id") != c.formID || seen[0].form.Get("token") != "clerk-token" || seen[0].userAgent != "FastMCP-Clerk-OAuth" {
				t.Errorf("introspection requests = %+v", seen)
			}
		})
	}
}

func TestClerkTokenVerifierTransportFailure(t *testing.T) {
	t.Parallel()
	api := newOpaqueAPI(t, nil)
	v := clerkVerifier(t, api, func(o *providers.ClerkVerifierOptions) { o.HTTPClient = refusingClient })
	if got := verify(v, "clerk-token"); got != "error: providers: Clerk token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

func TestClerkTokenVerifierDomainThatIsNotAHost(t *testing.T) {
	t.Parallel()
	api := newOpaqueAPI(t, nil)
	v := clerkVerifier(t, api, func(o *providers.ClerkVerifierOptions) { o.Domain = "clerk\x7f.example.com" })
	if got := verify(v, "clerk-token"); !strings.Contains(got, "invalid control character") {
		t.Errorf("verify = %q", got)
	}
}

func TestClerkNeedsADomain(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewClerkTokenVerifier(providers.ClerkVerifierOptions{Domain: "https://"}); err == nil || !strings.Contains(err.Error(), "Domain") {
		t.Errorf("NewClerkTokenVerifier err = %v", err)
	}
	if _, err := providers.NewClerk(providers.ClerkOptions{Proxy: proxyOptions()}); err == nil || !strings.Contains(err.Error(), "Domain") {
		t.Errorf("NewClerk err = %v", err)
	}
}

func TestClerkDefaults(t *testing.T) {
	t.Parallel()
	proxy, err := providers.NewClerk(providers.ClerkOptions{Domain: "https://" + clerkDomain + "/", Proxy: proxyOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"openid", "email", "profile"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != "https://"+clerkDomain+"/oauth/authorize" {
		t.Errorf("upstream = %s", got)
	}
	if upstream.Query().Get("prompt") != "" {
		t.Errorf("upstream has extra parameters: %s", upstream.RawQuery)
	}
	metadata := s.getJSON("/.well-known/oauth-authorization-server")
	if metadata["issuer"] != "http://localhost:8000/" || !slices.Equal(anyStrings(metadata["scopes_supported"]), []string{"openid", "email", "profile"}) {
		t.Errorf("metadata = %v", metadata)
	}
}

func TestClerkOptionsPassThrough(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.ExtraAuthorizeParams = map[string]string{"prompt": "login"}
	opts.ValidScopes = []string{"openid", "email", "profile", "offline_access"}
	opts.IssuerURL = "https://issuer.example.com"
	proxy, err := providers.NewClerk(providers.ClerkOptions{Domain: clerkDomain, Proxy: opts, RequiredScopes: []string{"openid"}})
	if err != nil {
		t.Fatal(err)
	}
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	metadata := s.getJSON("/.well-known/oauth-authorization-server")
	if upstream.Query().Get("prompt") != "login" || !slices.Equal(proxy.RequiredScopes(), []string{"openid"}) {
		t.Errorf("upstream = %s, required = %v", upstream, proxy.RequiredScopes())
	}
	if metadata["issuer"] != "https://issuer.example.com/" || !slices.Equal(anyStrings(metadata["scopes_supported"]), opts.ValidScopes) {
		t.Errorf("metadata = %v", metadata)
	}
}

func TestClerkLogin(t *testing.T) {
	t.Parallel()
	instance := newVendorIDP(t, "clerk")
	instance.SetTokenOptions(authtest.TokenOptions{Scope: "openid email profile"})
	instance.Handle(clerkInfo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		if id != "upstream-client" || secret != "upstream-secret" || r.PostFormValue("token") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"active": true, "sub": "user_1", "aud": "upstream-client", "scope": "openid email profile"}`))
	}))
	instance.Handle(clerkUserinfo, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(clerkProfile))
	}))
	opts := proxyOptions()
	opts.UpstreamAuthorizationEndpoint, _ = instance.Doc["authorization_endpoint"].(string)
	opts.UpstreamTokenEndpoint, _ = instance.Doc["token_endpoint"].(string)
	proxy, err := providers.NewClerk(providers.ClerkOptions{
		Domain: "clerk.clerk.com",
		Proxy:  opts,
		Verifier: providers.ClerkVerifierOptions{HTTPClient: &http.Client{Transport: opaqueRewrite(func(u *url.URL) {
			moved, _ := url.Parse(instance.URL(u.String()))
			*u = *moved
		})}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens := newRouteServer(t, proxy).login(nil)
	if got := verify(proxy, tokens.AccessToken); got != "user_1" {
		t.Errorf("verify = %q (%s)", got, tokens.raw)
	}
}
