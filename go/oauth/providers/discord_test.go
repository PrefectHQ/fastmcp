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

const discordTestInfo = `{
	"application": {"id": "123456789", "name": "Notes"},
	"scopes": ["identify", "email"],
	"expires": "2099-01-01T00:00:00.123000+00:00",
	"user": {"id": "80351110224678912", "username": "nelly", "discriminator": "1337", "avatar": "8342729096ea3675442027381ff50dfe", "email": "nelly@example.com", "verified": true, "locale": "en-US"}
}`

// discordTestAPI is Discord's /oauth2/@me endpoint, answering as a test
// says.
type discordTestAPI struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	body   string
}

func newDiscordTestAPI(t *testing.T) *discordTestAPI {
	t.Helper()
	a := &discordTestAPI{status: http.StatusOK, body: discordTestInfo}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		status, body := a.status, a.body
		a.mu.Unlock()
		if r.URL.Path != "/api/oauth2/@me" || r.Header.Get("Authorization") != "Bearer discord-token" || r.Header.Get("User-Agent") != "FastMCP-Discord-OAuth" {
			status, body = http.StatusBadRequest, ""
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *discordTestAPI) set(status int, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status, a.body = status, body
}

func discordTestVerifier(t *testing.T, a *discordTestAPI, required ...string) *providers.DiscordTokenVerifier {
	t.Helper()
	v, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{
		ExpectedClientID: "123456789",
		RequiredScopes:   required,
		APIURL:           a.URL + "/api/",
		Logger:           quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDiscordTokenVerifierVerdicts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		status   int
		body     string
		required []string
		want     string
	}{
		{"valid", 200, discordTestInfo, []string{"identify"}, "80351110224678912"},
		{"missing scope", 200, discordTestInfo, []string{"guilds"}, "refused"},
		{"another application", 200, `{"application": {"id": "987"}, "scopes": ["identify"], "user": {"id": "1"}}`, nil, "refused"},
		{"no application", 200, `{"scopes": ["identify"], "user": {"id": "1"}}`, nil, "refused"},
		{"numeric application ID", 200, `{"application": {"id": 123456789}, "user": {"id": "1"}}`, nil, "1"},
		{"expired", 200, `{"application": {"id": "123456789"}, "expires": "2020-01-01T00:00:00Z", "user": {"id": "1"}}`, nil, "refused"},
		{"unreadable expiry", 200, `{"application": {"id": "123456789"}, "expires": "soon", "user": {"id": "1"}}`, nil, "refused"},
		{"no user", 200, `{"application": {"id": "123456789"}}`, nil, ""},
		{"invalid token", 401, `{"message": "401: Unauthorized"}`, nil, "refused"},
		{"server error", 502, ``, nil, "error: providers: Discord token verification unavailable: HTTP 502"},
		{"rate limit", 429, ``, nil, "error: providers: Discord token verification unavailable: HTTP 429"},
		{"malformed", 200, `not json`, nil, "error: providers: Discord token verification unavailable: an invalid response"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newDiscordTestAPI(t)
			a.set(c.status, c.body)
			if got := verify(discordTestVerifier(t, a, c.required...), "discord-token"); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDiscordTokenVerifierTransportFailure(t *testing.T) {
	t.Parallel()
	v, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{ExpectedClientID: "123456789", HTTPClient: refusingClient, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	if got := verify(v, "discord-token"); got != "error: providers: Discord token verification unavailable: a transport error" {
		t.Errorf("verify = %q", got)
	}
}

func TestDiscordTokenVerifierClaims(t *testing.T) {
	t.Parallel()
	a := newDiscordTestAPI(t)
	verified, err := discordTestVerifier(t, a).VerifyToken(t.Context(), "discord-token")
	if err != nil {
		t.Fatal(err)
	}
	if verified.ClientID != "123456789" || !slices.Equal(verified.Scopes, []string{"identify", "email"}) || !verified.ExpiresAt.Equal(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("verified = %+v", verified)
	}
	want := map[string]any{"sub": "80351110224678912", "username": "nelly", "discriminator": "1337", "email": "nelly@example.com", "verified": true, "locale": "en-US"}
	for k, v := range want {
		if verified.Claims[k] != v {
			t.Errorf("claim %s = %v, want %v", k, verified.Claims[k], v)
		}
	}
	if info, _ := verified.Claims["discord_token_info"].(map[string]any); info["expires"] == nil {
		t.Errorf("discord_token_info = %v", verified.Claims["discord_token_info"])
	}
}

func TestNewDiscordTokenVerifierNeedsAClientID(t *testing.T) {
	t.Parallel()
	if _, err := providers.NewDiscordTokenVerifier(providers.DiscordVerifierOptions{}); err == nil || !strings.Contains(err.Error(), "ExpectedClientID") {
		t.Errorf("err = %v", err)
	}
}

func TestNewDiscordDefaults(t *testing.T) {
	t.Parallel()
	proxy, err := providers.NewDiscord(providers.DiscordOptions{Proxy: proxyOptions()})
	if err != nil {
		t.Fatal(err)
	}
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != "https://discord.com/oauth2/authorize" {
		t.Errorf("upstream = %s", got)
	}
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"identify"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	if _, ok := s.routes["/revoke"]; ok {
		t.Error("the proxy serves /revoke, but Discord's provider names no revocation endpoint")
	}
}

func TestNewDiscordNeedsAClientID(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.UpstreamClientID = ""
	if _, err := providers.NewDiscord(providers.DiscordOptions{Proxy: opts}); err == nil || !strings.Contains(err.Error(), "UpstreamClientID") {
		t.Errorf("err = %v", err)
	}
}

func TestNewDiscordKeepsTheProxySecureDefaults(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.AllowedClientRedirectURIs = nil
	if _, err := providers.NewDiscord(providers.DiscordOptions{Proxy: opts}); err == nil {
		t.Error("NewDiscord took ConsentExternal without redirect patterns")
	}
}

// discordTestMe answers /oauth2/@me for the fake IdP's access tokens, as
// Discord's does for its own: the application the token was issued to,
// its scopes, and the user, read from the token's claims.
func discordTestMe(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var claims map[string]any
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	_ = json.Unmarshal(payload, &claims)
	scope, _ := claims["scope"].(string)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"application": map[string]any{"id": claims["client_id"]},
		"scopes":      strings.Fields(scope),
		"expires":     time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"user":        map[string]any{"id": claims["sub"], "username": claims["sub"]},
	})
}

func TestDiscordLogin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		clientID string
		want     string
	}{
		{"the proxy's application", "", "alice"},
		{"another application", "another-application", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			discord := newVendorIDP(t, "discord")
			discord.Handle("/api/oauth2/@me", http.HandlerFunc(discordTestMe))
			if c.clientID != "" {
				discord.SetTokenOptions(authtest.TokenOptions{Claims: map[string]any{"client_id": c.clientID}})
			}
			opts := proxyOptions()
			opts.UpstreamAuthorizationEndpoint, _ = discord.Doc["authorization_endpoint"].(string)
			opts.UpstreamTokenEndpoint, _ = discord.Doc["token_endpoint"].(string)
			proxy, err := providers.NewDiscord(providers.DiscordOptions{
				Proxy:    opts,
				Verifier: providers.DiscordVerifierOptions{APIURL: discord.URL("https://discord.com/api")},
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
