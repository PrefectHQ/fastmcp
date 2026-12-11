package providers_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// googleTestReply is how the fake Google API answers one endpoint.
type googleTestReply struct {
	status int
	body   string
}

// googleTestAPI is Google's tokeninfo and userinfo endpoints, answering as
// a test says, and keeping the requests.
type googleTestAPI struct {
	*httptest.Server
	mu       sync.Mutex
	info     googleTestReply
	user     googleTestReply
	requests []*http.Request
}

const (
	googleTestInfo = `{"aud": "123.apps.googleusercontent.com", "sub": "12345", "scope": "openid https://www.googleapis.com/auth/userinfo.email", "email": "user@example.com", "email_verified": "true", "expires_in": "3600"}`
	googleTestUser = `{"id": "12345", "email": "user@example.com", "verified_email": true, "name": "Test User", "given_name": "Test", "family_name": "User", "picture": "https://example.com/photo.jpg", "locale": "en"}`
)

func newGoogleTestAPI(t *testing.T) *googleTestAPI {
	t.Helper()
	a := &googleTestAPI{info: googleTestReply{200, googleTestInfo}, user: googleTestReply{200, googleTestUser}}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.requests = append(a.requests, r)
		reply := a.info
		if r.URL.Path == "/userinfo" {
			reply = a.user
		}
		a.mu.Unlock()
		w.WriteHeader(reply.status)
		_, _ = w.Write([]byte(reply.body))
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *googleTestAPI) set(info, user *googleTestReply) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if info != nil {
		a.info = *info
	}
	if user != nil {
		a.user = *user
	}
}

func (a *googleTestAPI) sent() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func googleTestVerifier(a *googleTestAPI, mutate ...func(*providers.GoogleVerifierOptions)) *providers.GoogleTokenVerifier {
	opts := providers.GoogleVerifierOptions{TokenInfoURL: a.URL + "/tokeninfo", UserInfoURL: a.URL + "/userinfo", Logger: quiet}
	for _, m := range mutate {
		m(&opts)
	}
	return providers.NewGoogleTokenVerifier(opts)
}

func TestGoogleTokenVerifierVerdicts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		info     googleTestReply
		required []string
		audience []string
		want     string
	}{
		{"valid", googleTestReply{200, googleTestInfo}, []string{"openid"}, nil, "12345"},
		{"short scope name", googleTestReply{200, googleTestInfo}, []string{"email"}, nil, "12345"},
		{"missing scope", googleTestReply{200, googleTestInfo}, []string{"profile"}, nil, "refused"},
		{"other scope", googleTestReply{200, `{"aud": "a", "sub": "1", "scope": "https://www.googleapis.com/auth/calendar"}`}, []string{"https://www.googleapis.com/auth/calendar"}, nil, "1"},
		{"audience matches", googleTestReply{200, googleTestInfo}, nil, []string{"123.apps.googleusercontent.com"}, "12345"},
		{"audience in a list", googleTestReply{200, googleTestInfo}, nil, []string{"other", "123.apps.googleusercontent.com"}, "12345"},
		{"other audience", googleTestReply{200, googleTestInfo}, nil, []string{"456.apps.googleusercontent.com"}, "refused"},
		{"no audience", googleTestReply{200, `{"sub": "12345", "scope": "openid"}`}, nil, nil, "refused"},
		{"no subject", googleTestReply{200, `{"aud": "a", "scope": "openid"}`}, nil, nil, "refused"},
		{"invalid token", googleTestReply{400, `{"error": "invalid_token"}`}, nil, nil, "refused"},
		{"server error", googleTestReply{503, ``}, nil, nil, "error: providers: Google token verification unavailable: HTTP 503"},
		{"rate limit", googleTestReply{429, ``}, nil, nil, "error: providers: Google token verification unavailable: HTTP 429"},
		{"malformed", googleTestReply{200, `not json`}, nil, nil, "error: providers: Google token verification unavailable: an invalid tokeninfo response"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newGoogleTestAPI(t)
			a.set(&c.info, nil)
			v := googleTestVerifier(a, func(o *providers.GoogleVerifierOptions) {
				o.RequiredScopes, o.Audience = c.required, c.audience
			})
			if got := verify(v, "ya29.token"); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestGoogleTokenVerifierTransportFailure(t *testing.T) {
	t.Parallel()
	a := newGoogleTestAPI(t)
	v := googleTestVerifier(a, func(o *providers.GoogleVerifierOptions) { o.HTTPClient = refusingClient })
	if got := verify(v, "ya29.token"); got != "error: providers: Google token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

func TestGoogleTokenVerifierClaims(t *testing.T) {
	t.Parallel()
	a := newGoogleTestAPI(t)
	before := time.Now()
	verified, err := googleTestVerifier(a).VerifyToken(t.Context(), "ya29.token")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"sub": "12345", "aud": "123.apps.googleusercontent.com", "email": "user@example.com", "email_verified": "true",
		"name": "Test User", "picture": "https://example.com/photo.jpg", "given_name": "Test", "family_name": "User", "locale": "en",
	}
	for k, v := range want {
		if verified.Claims[k] != v {
			t.Errorf("claim %s = %v, want %v", k, verified.Claims[k], v)
		}
	}
	if verified.ClientID != "12345" || !slices.Equal(verified.Scopes, []string{"openid", "https://www.googleapis.com/auth/userinfo.email"}) {
		t.Errorf("verified = %+v", verified)
	}
	if expires := verified.ExpiresAt.Sub(before); expires < time.Hour || expires > time.Hour+time.Minute {
		t.Errorf("expires in %v", expires)
	}
	if user, _ := verified.Claims["google_user_data"].(map[string]any); user["id"] != "12345" {
		t.Errorf("google_user_data = %v", verified.Claims["google_user_data"])
	}
}

func TestGoogleTokenVerifierExpiresIn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		expiresIn string
		expires   bool
	}{
		{"string", `"60"`, true},
		{"number", `60`, true},
		{"not a number", `"soon"`, false},
		{"absent", `null`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newGoogleTestAPI(t)
			a.set(&googleTestReply{200, `{"aud": "a", "sub": "1", "expires_in": ` + c.expiresIn + `}`}, nil)
			verified, err := googleTestVerifier(a).VerifyToken(t.Context(), "ya29.token")
			if err != nil || verified.ExpiresAt.IsZero() == c.expires {
				t.Errorf("ExpiresAt = %v, %v", verified, err)
			}
		})
	}
}

func TestGoogleTokenVerifierWithoutUserInfo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		user googleTestReply
	}{
		{"refused", googleTestReply{401, ``}},
		{"empty", googleTestReply{200, `{}`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newGoogleTestAPI(t)
			a.set(&googleTestReply{200, `{"aud": "a", "sub": "1", "email": "", "email_verified": false}`}, &c.user)
			verified, err := googleTestVerifier(a).VerifyToken(t.Context(), "ya29.token")
			if err != nil || verified.Claims["google_user_data"] != nil || verified.Claims["name"] != nil || verified.Claims["email"] != nil {
				t.Errorf("verified = %+v, %v", verified, err)
			}
		})
	}
}

func TestGoogleTokenVerifierSendsTheTokenAsABearer(t *testing.T) {
	t.Parallel()
	a := newGoogleTestAPI(t)
	_ = verify(googleTestVerifier(a), "my-access-token")
	for _, r := range a.sent() {
		if r.Header.Get("Authorization") != "Bearer my-access-token" || strings.Contains(r.URL.String(), "my-access-token") || r.Header.Get("User-Agent") != "FastMCP-Google-OAuth" {
			t.Errorf("request %s %v", r.URL, r.Header)
		}
	}
}

func TestGoogleTokenVerifierRequiredScopes(t *testing.T) {
	t.Parallel()
	v := providers.NewGoogleTokenVerifier(providers.GoogleVerifierOptions{RequiredScopes: []string{"openid", "email", "profile", "https://www.googleapis.com/auth/calendar"}})
	want := []string{"openid", "https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile", "https://www.googleapis.com/auth/calendar"}
	if got := v.RequiredScopes(); !slices.Equal(got, want) {
		t.Errorf("RequiredScopes = %v", got)
	}
}

func TestGoogleTokenVerifierCaches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ttl  time.Duration
		want int
	}{
		{"off by default", 0, 4},
		{"on with a TTL", time.Minute, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newGoogleTestAPI(t)
			v := googleTestVerifier(a, func(o *providers.GoogleVerifierOptions) { o.CacheTTL = c.ttl })
			first, second := verify(v, "ya29.token"), verify(v, "ya29.token")
			if first != "12345" || second != "12345" || len(a.sent()) != c.want {
				t.Errorf("verify = %q, %q; requests = %d, want %d", first, second, len(a.sent()), c.want)
			}
		})
	}
}

func TestGoogleTokenVerifierDoesNotCacheFailures(t *testing.T) {
	t.Parallel()
	a := newGoogleTestAPI(t)
	v := googleTestVerifier(a, func(o *providers.GoogleVerifierOptions) { o.CacheTTL = time.Minute })
	a.set(&googleTestReply{400, ``}, nil)
	_ = verify(v, "ya29.token")
	a.set(&googleTestReply{200, googleTestInfo}, nil)
	if got := verify(v, "ya29.token"); got != "12345" {
		t.Errorf("verify after a failure = %q", got)
	}
}

func TestNewGoogleDefaults(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.UpstreamClientID = "123.apps.googleusercontent.com"
	proxy, err := providers.NewGoogle(providers.GoogleOptions{Proxy: opts})
	if err != nil {
		t.Fatal(err)
	}
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != "https://accounts.google.com/o/oauth2/v2/auth" {
		t.Errorf("upstream = %s", got)
	}
	if q := upstream.Query(); q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("client_id") != "123.apps.googleusercontent.com" {
		t.Errorf("upstream query = %v", q)
	}
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"openid"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	if _, ok := s.routes["/revoke"]; ok {
		t.Error("the proxy serves /revoke, but Google's provider names no revocation endpoint")
	}
}

func TestNewGoogleAuthorizeParams(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra map[string]string
		want  map[string]string
	}{
		{"override", map[string]string{"prompt": "select_account"}, map[string]string{"prompt": "select_account", "access_type": "offline"}},
		{"add", map[string]string{"login_hint": "user@example.com"}, map[string]string{"login_hint": "user@example.com", "access_type": "offline", "prompt": "consent"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := proxyOptions()
			opts.ExtraAuthorizeParams = c.extra
			proxy, err := providers.NewGoogle(providers.GoogleOptions{Proxy: opts})
			if err != nil {
				t.Fatal(err)
			}
			_, upstream := newRouteServer(t, proxy).upstreamAuthorize(nil)
			for k, v := range c.want {
				if got := upstream.Query().Get(k); got != v {
					t.Errorf("%s = %q, want %q", k, got, v)
				}
			}
		})
	}
}

func TestNewGoogleScopesSupported(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		required []string
		valid    []string
		want     []string
	}{
		{"valid scopes normalized", nil, []string{"openid", "email", "profile"}, []string{"openid", "https://www.googleapis.com/auth/userinfo.email", "https://www.googleapis.com/auth/userinfo.profile"}},
		{"default to required", []string{"openid", "email"}, nil, []string{"openid", "https://www.googleapis.com/auth/userinfo.email"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := proxyOptions()
			opts.ValidScopes = c.valid
			proxy, err := providers.NewGoogle(providers.GoogleOptions{Proxy: opts, RequiredScopes: c.required})
			if err != nil {
				t.Fatal(err)
			}
			metadata := newRouteServer(t, proxy).getJSON("/.well-known/oauth-authorization-server")
			if got := anyStrings(metadata["scopes_supported"]); !slices.Equal(got, c.want) {
				t.Errorf("scopes_supported = %v, want %v", got, c.want)
			}
		})
	}
}

func TestNewGoogleNeedsAClientID(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.UpstreamClientID = ""
	if _, err := providers.NewGoogle(providers.GoogleOptions{Proxy: opts}); err == nil || !strings.Contains(err.Error(), "UpstreamClientID") {
		t.Errorf("err = %v", err)
	}
}

func TestNewGoogleKeepsTheProxySecureDefaults(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.AllowedClientRedirectURIs = nil
	if _, err := providers.NewGoogle(providers.GoogleOptions{Proxy: opts}); err == nil {
		t.Error("NewGoogle took ConsentExternal without redirect patterns")
	}
}

// googleTestTokenInfo answers tokeninfo for the fake IdP's access tokens,
// as Google's does for its own: the client the token was issued to, the
// subject, and the scopes, read from the token's claims.
func googleTestTokenInfo(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	var claims map[string]any
	if len(parts) != 3 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(payload, &claims)
	_ = json.NewEncoder(w).Encode(map[string]any{"aud": claims["client_id"], "sub": claims["sub"], "scope": claims["scope"], "expires_in": "3599"})
}

func TestGoogleLogin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		clientID string
		want     string
	}{
		{"the proxy's client", "", "alice"},
		// A token Google issued to another OAuth client is refused, though
		// it names the same user.
		{"another client", "another-client", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			google := newVendorIDP(t, "google")
			google.Handle("/_/oauth2.googleapis.com/tokeninfo", http.HandlerFunc(googleTestTokenInfo))
			google.Handle("/_/www.googleapis.com/oauth2/v2/userinfo", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(googleTestUser))
			}))
			if c.clientID != "" {
				google.SetTokenOptions(authtest.TokenOptions{Claims: map[string]any{"client_id": c.clientID}})
			}
			opts := proxyOptions()
			opts.UpstreamAuthorizationEndpoint, _ = google.Doc["authorization_endpoint"].(string)
			opts.UpstreamTokenEndpoint, _ = google.Doc["token_endpoint"].(string)
			opts.ValidScopes = []string{"openid", "email"}
			proxy, err := providers.NewGoogle(providers.GoogleOptions{
				Proxy: opts,
				Verifier: providers.GoogleVerifierOptions{
					TokenInfoURL: google.URL("https://oauth2.googleapis.com/tokeninfo"),
					UserInfoURL:  google.URL("https://www.googleapis.com/oauth2/v2/userinfo"),
				},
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
