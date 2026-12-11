package oauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

// managerFor returns a manager whose documents come from host.
func managerFor(host *docHost, opts CIMDOptions) *CIMDManager {
	clock := newTestClock()
	opts.Now = clock.Now
	opts.Fetcher = host.fetcher(clock)
	return NewCIMDManager(opts)
}

func TestGetClientBuildsTheClientFromTheDocument(t *testing.T) {
	t.Parallel()
	doc := withMember(documentFor(testDocURL), `"scope": "read admin", "grant_types": ["authorization_code", "refresh_token"], "token_endpoint_auth_method": "private_key_jwt", "jwks": {"keys": []}`)
	host := newDocHost(t, respond(doc))
	m := managerFor(host, CIMDOptions{ValidScopes: []string{"read", "write"}, AllowedRedirectPatterns: DefaultLocalhostPatterns})
	client, err := m.GetClient(t.Context(), testDocURL)
	if err != nil || client == nil {
		t.Fatalf("GetClient = %+v, %v", client, err)
	}
	got := []string{client.ClientID, client.ClientName, client.Scope, strings.Join(client.GrantTypes, ","), client.TokenEndpointAuthMethod, client.ClientSecret, strings.Join(client.RedirectURIs, ",")}
	want := []string{testDocURL, "Example", "read", "authorization_code,refresh_token", "private_key_jwt", "", ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("client = %q, want %q", got, want)
	}
	if client.CIMD == nil || client.CIMD.ClientID != testDocURL {
		t.Errorf("client.CIMD = %+v, want the document", client.CIMD)
	}
	if policy, ok := client.RedirectPolicy.(cimdRedirects); !ok || len(policy.patterns) != 2 {
		t.Errorf("client.RedirectPolicy = %#v, want the CIMD rule with the patterns", client.RedirectPolicy)
	}
}

func TestGetClientScope(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		member string
		valid  []string
		want   string
	}{
		"the document's":            {`"scope": "read admin"`, nil, "read admin"},
		"narrowed to valid scopes":  {`"scope": "read admin"`, []string{"read"}, "read"},
		"none valid":                {`"scope": "admin"`, []string{"read"}, ""},
		"the default without scope": {`"software_id": "x"`, []string{"read"}, "default"},
		"the default for empty":     {`"scope": ""`, []string{"read"}, "default"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, respond(withMember(documentFor(testDocURL), c.member)))
			m := managerFor(host, CIMDOptions{DefaultScope: "default", ValidScopes: c.valid})
			client, err := m.GetClient(t.Context(), testDocURL)
			if err != nil || client == nil || client.Scope != c.want {
				t.Errorf("GetClient = %+v, %v, want scope %q", client, err, c.want)
			}
		})
	}
}

func TestGetClientReturnsNothingForAClientItCannotResolve(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		clientID string
		handler  http.HandlerFunc
		requests int
		logged   bool
	}{
		"not a document URL": {"client-123", respond(documentFor(testDocURL)), 0, false},
		"a failed fetch": {testDocURL, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "upstream says no", http.StatusInternalServerError)
		}, 1, true},
		"an invalid document": {testDocURL, respond(`{}`), 1, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := newDocHost(t, c.handler)
			var logs bytes.Buffer
			m := managerFor(host, CIMDOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			client, err := m.GetClient(t.Context(), c.clientID)
			if client != nil || err != nil {
				t.Errorf("GetClient = %+v, %v, want nil, nil", client, err)
			}
			if n := len(host.requestHeaders()); n != c.requests {
				t.Errorf("requests = %d, want %d", n, c.requests)
			}
			if got := strings.Contains(logs.String(), "CIMD fetch failed"); got != c.logged {
				t.Errorf("logged = %v, want %v: %s", got, c.logged, logs.String())
			}
		})
	}
}

func TestGetClientReturnsTheContextErrorWhenTheCallerGivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var requests atomic.Int32
		release := make(chan struct{})
		m := NewCIMDManager(CIMDOptions{Fetcher: heldFetcher(release, &requests)})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		client, err := m.GetClient(ctx, testDocURL)
		if client != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("GetClient = %+v, %v, want context.Canceled", client, err)
		}
		close(release)
		synctest.Wait()
	})
}

func ptr(s string) *string { return &s }

func TestCIMDRedirectsFollowProxyDCRClient(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		redirects       []string
		patterns        []string
		applicationType string
		requested       *string
		want            string
		wantErr         string
	}{
		"a match": {
			redirects: []string{"http://localhost:*/callback"}, requested: ptr("http://localhost:3000/callback"),
			want: "http://localhost:3000/callback",
		},
		"no match in the document": {
			redirects: []string{"http://localhost:*/callback"}, requested: ptr("http://localhost:3000/other"),
			wantErr: "Redirect URI 'http://localhost:3000/other' does not match CIMD redirect_uris.",
		},
		"a match in the document but not the patterns": {
			redirects: []string{"https://app.example.com/cb"}, patterns: DefaultLocalhostPatterns, requested: ptr("https://app.example.com/cb"),
			wantErr: "Redirect URI 'https://app.example.com/cb' does not match allowed patterns.",
		},
		"a match in both": {
			redirects: []string{"http://localhost:*/callback"}, patterns: DefaultLocalhostPatterns, requested: ptr("http://localhost:3000/callback"),
			want: "http://localhost:3000/callback",
		},
		"empty patterns allow nothing": {
			redirects: []string{"http://localhost:*/callback"}, patterns: []string{}, requested: ptr("http://localhost:3000/callback"),
			wantErr: "Redirect URI 'http://localhost:3000/callback' does not match allowed patterns.",
		},
		"an unsafe scheme": {
			redirects: []string{"javascript:*"}, requested: ptr("javascript:alert(1)"),
			wantErr: "Redirect URI 'javascript:alert(1)' uses an unsafe scheme.",
		},
		"http to another host for a native client": {
			redirects: []string{"http://app.example.com/cb"}, requested: ptr("http://app.example.com/cb"),
			wantErr: "Redirect URI 'http://app.example.com/cb' is not allowed for application_type 'None'.",
		},
		"loopback for a web client": {
			redirects: []string{"http://localhost:*/callback"}, applicationType: "web", requested: ptr("http://localhost:3000/callback"),
			wantErr: "Redirect URI 'http://localhost:3000/callback' is not allowed for application_type 'web'.",
		},
		"none requested and one listed": {
			redirects: []string{"https://app.example.com/cb"}, want: "https://app.example.com/cb",
		},
		"none requested and one listed, normalized": {
			redirects: []string{"HTTPS://App.Example.com:443/cb"}, want: "https://app.example.com/cb",
		},
		"none requested and a pattern listed": {
			redirects: []string{"http://localhost:*/callback"},
			wantErr:   "redirect_uri must be specified when CIMD redirect_uris uses wildcards.",
		},
		"none requested and two listed": {
			redirects: []string{"https://a.example.com/cb", "https://b.example.com/cb"},
			wantErr:   "redirect_uri must be specified when CIMD lists multiple redirect_uris.",
		},
		"none requested and the one listed is no URL": {
			redirects: []string{"http://[::1/cb"},
			wantErr:   "Invalid CIMD redirect_uri: Input should be a valid URL, invalid IPv6 address",
		},
		"none requested and the one listed fails the patterns": {
			redirects: []string{"https://app.example.com/cb"}, patterns: DefaultLocalhostPatterns,
			wantErr: "Redirect URI 'https://app.example.com/cb' does not match allowed patterns.",
		},
		"none requested and the one listed fails the application type": {
			redirects: []string{"http://app.example.com/cb"},
			wantErr:   "Redirect URI 'http://app.example.com/cb' is not allowed for application_type 'None'.",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &Client{
				ClientID:        testDocURL,
				ApplicationType: c.applicationType,
				CIMD:            &CIMDDocument{ClientID: testDocURL, RedirectURIs: c.redirects},
				RedirectPolicy:  cimdRedirects{patterns: c.patterns},
			}
			got, err := client.ValidateRedirectURI(c.requested)
			checkRedirect(t, got, err, c.want, c.wantErr)
		})
	}
}

func checkRedirect(t *testing.T, got string, err error, want, wantErr string) {
	t.Helper()
	if wantErr == "" {
		if err != nil || got != want {
			t.Errorf("ValidateRedirectURI = %q, %v, want %q", got, err, want)
		}
		return
	}
	refusal, ok := errors.AsType[*InvalidRedirectURIError](err)
	if !ok || refusal.Message != wantErr {
		t.Errorf("ValidateRedirectURI = %q, %v, want %q", got, err, wantErr)
	}
}

func TestCIMDRedirectsRefuseAClientWithoutADocument(t *testing.T) {
	t.Parallel()
	client := &Client{ClientID: testDocURL, RedirectPolicy: cimdRedirects{}}
	got, err := client.ValidateRedirectURI(ptr("http://localhost:3000/callback"))
	checkRedirect(t, got, err, "", "Client has no CIMD document")
}

// jwksManager returns a client whose document names the IDP's JWKS, and a
// manager that fetches it over plain HTTP, since the ssrf package refuses
// the IDP's loopback address.
func jwksManager(t *testing.T, clock *testClock) (*CIMDManager, *Client, *authtest.IDP) {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	m := NewCIMDManager(CIMDOptions{Now: clock.Now, Fetcher: &CIMDFetcher{send: (&docHost{client: http.DefaultClient}).send}})
	client := &Client{ClientID: testDocURL, CIMD: &CIMDDocument{
		ClientID:                testDocURL,
		RedirectURIs:            []string{"http://localhost:*/callback"},
		TokenEndpointAuthMethod: testAuthMethod,
		JWKSURI:                 idp.JWKSURI(),
	}}
	return m, client, idp
}

const testAuthMethod = "private_key_jwt"

const testAudience = "https://server.example.com/token"

// idpAssertion returns an assertion the IDP signs for the test client,
// valid for a minute.
func idpAssertion(idp *authtest.IDP, clock *testClock, jti string) string {
	now := clock.Now().Unix()
	return idp.Token(map[string]any{
		"iss": testDocURL, "sub": testDocURL, "aud": testAudience,
		"iat": now, "exp": now + 60, "jti": jti,
	})
}

func TestValidatePrivateKeyJWTUsesTheJWKSURIAndKeepsItsVerifier(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	m, client, idp := jwksManager(t, clock)
	for _, jti := range []string{"a", "b"} {
		if err := m.ValidatePrivateKeyJWT(t.Context(), idpAssertion(idp, clock, jti), client, testAudience); err != nil {
			t.Fatal(err)
		}
	}
	if n := idp.Requests(idp.JWKSURI()); n != 1 {
		t.Errorf("JWKS requests = %d, want 1", n)
	}
	if len(m.verifiers) != 1 {
		t.Errorf("verifiers = %d, want 1", len(m.verifiers))
	}
}

func TestCIMDManagerKeepsAtMost100Verifiers(t *testing.T) {
	t.Parallel()
	m := NewCIMDManager(CIMDOptions{})
	doc := &CIMDDocument{JWKSURI: "https://client.example.com/jwks"}
	for i := range cimdMaxVerifiers + 1 {
		if _, err := m.verifier(doc, nil, "RS256", testDocURL, "https://server.example.com/token/"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.verifiers) != cimdMaxVerifiers || len(m.verifierAge) != cimdMaxVerifiers {
		t.Errorf("verifiers = %d, want %d", len(m.verifiers), cimdMaxVerifiers)
	}
	if _, kept := m.verifiers[strings.Join([]string{doc.JWKSURI, testDocURL, "https://server.example.com/token/0", "RS256"}, "|")]; kept {
		t.Error("the first verifier is still kept, want it evicted")
	}
}

func TestValidatePrivateKeyJWTRefusesAClientOverItsShareOfTheJTICache(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	var logs bytes.Buffer
	m, client, idp := jwksManager(t, clock)
	m.logger = slog.New(slog.NewTextHandler(&logs, nil))
	m.replay.logger = m.logger
	m.replay.maxPerClient = 1
	check := func(jti, want string) {
		t.Helper()
		err := m.ValidatePrivateKeyJWT(t.Context(), idpAssertion(idp, clock, jti), client, testAudience)
		if got := messageOf(err); got != want {
			t.Errorf("assertion %s: error %q, want %q", jti, got, want)
		}
	}
	check("a", "")
	check("b", "Server overloaded, please retry")
	if !strings.Contains(logs.String(), "JTI cache full for a client") {
		t.Errorf("logs = %s, want the capacity warning", logs.String())
	}
	// Once a's assertion has expired, allowing for clock skew, its jti
	// makes room.
	clock.Advance(time.Minute + cimdClockSkew*time.Second + time.Second)
	check("b", "")
}

func messageOf(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestValidatePrivateKeyJWTForgetsAJTIOnlyAfterItsAssertionExpires(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	m, client, idp := jwksManager(t, clock)
	first := idpAssertion(idp, clock, "a")
	if err := m.ValidatePrivateKeyJWT(t.Context(), first, client, testAudience); err != nil {
		t.Fatal(err)
	}
	// Within the clock skew after exp, the assertion is still accepted,
	// so its jti is still remembered.
	clock.Advance(time.Minute + 29*time.Second)
	if err := m.ValidatePrivateKeyJWT(t.Context(), first, client, testAudience); messageOf(err) != "Assertion replay detected: jti a already used" {
		t.Errorf("replay within the skew = %v, want refused", err)
	}
	// A new assertion may reuse the jti once the old one can no longer be
	// replayed, and the periodic cleanup drops the old entry.
	clock.Advance(2 * time.Second)
	if err := m.ValidatePrivateKeyJWT(t.Context(), idpAssertion(idp, clock, "a"), client, testAudience); err != nil {
		t.Errorf("reused jti after expiry = %v, want accepted", err)
	}
	clock.Advance(2 * time.Minute)
	if err := m.ValidatePrivateKeyJWT(t.Context(), idpAssertion(idp, clock, "b"), client, testAudience); err != nil {
		t.Fatal(err)
	}
	if _, kept := m.replay.until[replayKey{testDocURL, "a"}]; kept || len(m.replay.until) != 1 {
		t.Errorf("jtis = %v, want only b's", m.replay.until)
	}
}
