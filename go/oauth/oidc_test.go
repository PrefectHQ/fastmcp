package oauth_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// The discovery cache is shared by every test in the process, so each
// test serves its documents from its own server, whose URL no other test
// fetches.

// validDocument is the smallest document the strict checks accept,
// Python's valid_oidc_configuration_dict, with the issuer of the server
// that serves it.
func validDocument() map[string]any {
	return map[string]any{ //nolint:gosec // G101: endpoint URLs, not credentials
		"issuer":                                servedIssuer,
		"authorization_endpoint":                "https://example.com/authorize",
		"token_endpoint":                        "https://example.com/oauth/token",
		"jwks_uri":                              "https://example.com/.well-known/jwks.json",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	}
}

// servedIssuer, in a document serveDocument serves, is replaced with the
// serving server's URL, so the document passes the issuer check.
const servedIssuer = "{issuer}"

// serveDocument serves body with status at the URL it returns, and
// counts the requests it answers.
func serveDocument(t *testing.T, status int, body string) (string, func() int) {
	t.Helper()
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(strings.ReplaceAll(body, servedIssuer, "http://"+r.Host))) //nolint:gosec // G705: a JSON test document, with the test server's own host
	}))
	t.Cleanup(srv.Close)
	return uniqueURL(srv.URL + "/.well-known/openid-configuration"), func() int {
		mu.Lock()
		defer mu.Unlock()
		return requests
	}
}

// documentURL serves doc, encoded as JSON.
func documentURL(t *testing.T, doc map[string]any) string {
	t.Helper()
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	configURL, _ := serveDocument(t, http.StatusOK, string(body))
	return configURL
}

// servedAs returns issuer's discovery URL and the options that fetch it
// from a test server that serves body, so that a real provider's document
// passes the issuer check.
func servedAs(t *testing.T, issuer, body string) (string, oauth.DiscoveryOptions) {
	t.Helper()
	served, _ := serveDocument(t, http.StatusOK, body)
	target, err := url.Parse(served)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: routeTo{target}}
	return uniqueURL(strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"), oauth.DiscoveryOptions{HTTPClient: client}
}

// routeTo sends a request for a discovery document to target's host, and
// any other request, such as the verifier's for the JWKS, where it names.
type routeTo struct{ target *url.URL }

func (r routeTo) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/.well-known/openid-configuration") {
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	}
	return http.DefaultTransport.RoundTrip(req)
}

// Google's discovery document, from
// https://accounts.google.com/.well-known/openid-configuration.
const googleDocument = `{
  "issuer": "https://accounts.google.com",
  "authorization_endpoint": "https://accounts.google.com/o/oauth2/v2/auth",
  "device_authorization_endpoint": "https://oauth2.googleapis.com/device/code",
  "token_endpoint": "https://oauth2.googleapis.com/token",
  "userinfo_endpoint": "https://openidconnect.googleapis.com/v1/userinfo",
  "revocation_endpoint": "https://oauth2.googleapis.com/revoke",
  "jwks_uri": "https://www.googleapis.com/oauth2/v3/certs",
  "response_types_supported": ["code", "token", "id_token", "code token", "code id_token", "token id_token", "code token id_token", "none"],
  "response_modes_supported": ["query", "fragment", "form_post"],
  "subject_types_supported": ["public"],
  "id_token_signing_alg_values_supported": ["RS256"],
  "scopes_supported": ["openid", "email", "profile"],
  "token_endpoint_auth_methods_supported": ["client_secret_post", "client_secret_basic"],
  "claims_supported": ["aud", "email", "email_verified", "exp", "family_name", "given_name", "iat", "iss", "name", "picture", "sub"],
  "code_challenge_methods_supported": ["plain", "S256"],
  "grant_types_supported": ["authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:device_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"]
}`

// An Auth0 tenant's discovery document, whose issuer ends in a slash and
// which has members OIDCConfiguration does not read, such as booleans.
const auth0Document = `{
  "issuer": "https://example.us.auth0.com/",
  "authorization_endpoint": "https://example.us.auth0.com/authorize",
  "token_endpoint": "https://example.us.auth0.com/oauth/token",
  "device_authorization_endpoint": "https://example.us.auth0.com/oauth/device/code",
  "userinfo_endpoint": "https://example.us.auth0.com/userinfo",
  "jwks_uri": "https://example.us.auth0.com/.well-known/jwks.json",
  "registration_endpoint": "https://example.us.auth0.com/oidc/register",
  "revocation_endpoint": "https://example.us.auth0.com/oauth/revoke",
  "scopes_supported": ["openid", "profile", "offline_access", "email"],
  "response_types_supported": ["code", "token", "id_token", "code token", "code id_token", "token id_token", "code token id_token"],
  "code_challenge_methods_supported": ["S256", "plain"],
  "response_modes_supported": ["query", "fragment", "form_post"],
  "subject_types_supported": ["public"],
  "token_endpoint_auth_methods_supported": ["client_secret_basic", "client_secret_post", "private_key_jwt"],
  "request_uri_parameter_supported": false,
  "request_parameter_supported": true,
  "id_token_signing_alg_values_supported": ["HS256", "RS256", "PS256"],
  "tls_client_certificate_bound_access_tokens": true,
  "end_session_endpoint": "https://example.us.auth0.com/oidc/logout"
}`

func TestFetchOIDCConfigurationDecodesProviderDocuments(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		document string
		want     oauth.OIDCConfiguration
	}{
		{
			name:     "google",
			document: googleDocument,
			want: oauth.OIDCConfiguration{ //nolint:gosec // G101: endpoint URLs, not credentials
				Issuer:                           "https://accounts.google.com",
				AuthorizationEndpoint:            "https://accounts.google.com/o/oauth2/v2/auth",
				TokenEndpoint:                    "https://oauth2.googleapis.com/token",
				UserinfoEndpoint:                 "https://openidconnect.googleapis.com/v1/userinfo",
				JWKSURI:                          "https://www.googleapis.com/oauth2/v3/certs",
				RevocationEndpoint:               "https://oauth2.googleapis.com/revoke",
				ScopesSupported:                  []string{"openid", "email", "profile"},
				ResponseTypesSupported:           []string{"code", "token", "id_token", "code token", "code id_token", "token id_token", "code token id_token", "none"},
				GrantTypesSupported:              []string{"authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:device_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"},
				SubjectTypesSupported:            []string{"public"},
				IDTokenSigningAlgValuesSupported: []string{"RS256"},
				TokenEndpointAuthMethods:         []string{"client_secret_post", "client_secret_basic"},
				CodeChallengeMethodsSupported:    []string{"plain", "S256"},
			},
		},
		{
			name:     "auth0",
			document: auth0Document,
			want: oauth.OIDCConfiguration{ //nolint:gosec // G101: endpoint URLs, not credentials
				Issuer:                           "https://example.us.auth0.com/",
				AuthorizationEndpoint:            "https://example.us.auth0.com/authorize",
				TokenEndpoint:                    "https://example.us.auth0.com/oauth/token",
				UserinfoEndpoint:                 "https://example.us.auth0.com/userinfo",
				JWKSURI:                          "https://example.us.auth0.com/.well-known/jwks.json",
				RegistrationEndpoint:             "https://example.us.auth0.com/oidc/register",
				RevocationEndpoint:               "https://example.us.auth0.com/oauth/revoke",
				ScopesSupported:                  []string{"openid", "profile", "offline_access", "email"},
				ResponseTypesSupported:           []string{"code", "token", "id_token", "code token", "code id_token", "token id_token", "code token id_token"},
				SubjectTypesSupported:            []string{"public"},
				IDTokenSigningAlgValuesSupported: []string{"HS256", "RS256", "PS256"},
				TokenEndpointAuthMethods:         []string{"client_secret_basic", "client_secret_post", "private_key_jwt"},
				CodeChallengeMethodsSupported:    []string{"S256", "plain"},
			},
		},
		{
			name:     "every member",
			document: `{"issuer": "https://idp.example", "authorization_endpoint": "https://idp.example/a", "token_endpoint": "https://idp.example/t", "jwks_uri": "https://idp.example/k", "response_types_supported": ["code"], "subject_types_supported": ["public"], "id_token_signing_alg_values_supported": ["RS256"], "introspection_endpoint": "https://idp.example/i", "service_documentation": "https://idp.example/docs"}`,
			want: oauth.OIDCConfiguration{ //nolint:gosec // G101: endpoint URLs, not credentials
				Issuer:                           "https://idp.example",
				AuthorizationEndpoint:            "https://idp.example/a",
				TokenEndpoint:                    "https://idp.example/t",
				JWKSURI:                          "https://idp.example/k",
				IntrospectionEndpoint:            "https://idp.example/i",
				ServiceDocumentation:             "https://idp.example/docs",
				ResponseTypesSupported:           []string{"code"},
				SubjectTypesSupported:            []string{"public"},
				IDTokenSigningAlgValuesSupported: []string{"RS256"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			configURL, opts := servedAs(t, tt.want.Issuer, tt.document)
			config, err := oauth.FetchOIDCConfiguration(t.Context(), configURL, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*config, tt.want) {
				t.Errorf("config = %+v, want %+v", *config, tt.want)
			}
		})
	}
}

func TestFetchOIDCConfigurationEnforcesStrictChecks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(doc map[string]any)
		want   string
	}{
		{"valid", func(map[string]any) {}, ""},
		{"issuer with a trailing slash", func(d map[string]any) { d["issuer"] = servedIssuer + "/" }, ""},
		{"issuer of another host", func(d map[string]any) { d["issuer"] = "https://example.com" }, "requires the issuer to be the URL the document was fetched from"},
		{"issuer with another path", func(d map[string]any) { d["issuer"] = servedIssuer + "/tenant" }, "requires the issuer to be the URL the document was fetched from"},
		{"no issuer", func(d map[string]any) { delete(d, "issuer") }, "Missing required configuration metadata: issuer"},
		{"empty issuer", func(d map[string]any) { d["issuer"] = "" }, "Missing required configuration metadata: issuer"},
		{"no authorization endpoint", func(d map[string]any) { delete(d, "authorization_endpoint") }, "Missing required configuration metadata: authorization_endpoint"},
		{"no token endpoint", func(d map[string]any) { delete(d, "token_endpoint") }, "Missing required configuration metadata: token_endpoint"},
		{"no JWKS URI", func(d map[string]any) { delete(d, "jwks_uri") }, "Missing required configuration metadata: jwks_uri"},
		{"no response types", func(d map[string]any) { delete(d, "response_types_supported") }, "Missing required configuration metadata: response_types_supported"},
		{"empty subject types", func(d map[string]any) { d["subject_types_supported"] = []string{} }, "Missing required configuration metadata: subject_types_supported"},
		{"no signing algorithms", func(d map[string]any) { delete(d, "id_token_signing_alg_values_supported") }, "Missing required configuration metadata: id_token_signing_alg_values_supported"},
		{"issuer not a URL", func(d map[string]any) { d["issuer"] = "not-a-URL" }, "Invalid URL for configuration metadata: issuer"},
		{"authorization endpoint without a host", func(d map[string]any) { d["authorization_endpoint"] = "https://" }, "Invalid URL for configuration metadata: authorization_endpoint"},
		{"token endpoint not http", func(d map[string]any) { d["token_endpoint"] = "ftp://example.com/token" }, "Invalid URL for configuration metadata: token_endpoint"},
		{"JWKS URI not http", func(d map[string]any) { d["jwks_uri"] = "file:///etc/jwks.json" }, "Invalid URL for configuration metadata: jwks_uri"},
		{"uppercase scheme", func(d map[string]any) { d["jwks_uri"] = "HTTPS://example.com/jwks" }, ""},
		// Python lets a document turn its own checks off; the Go port
		// leaves that to the caller's SkipStrictChecks.
		{"document says not strict", func(d map[string]any) {
			d["strict"] = false
			delete(d, "issuer")
		}, "Missing required configuration metadata: issuer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := validDocument()
			tt.mutate(doc)
			_, err := oauth.FetchOIDCConfiguration(t.Context(), documentURL(t, doc), oauth.DiscoveryOptions{})
			if got := errorText(err); !strings.Contains(got, tt.want) || (tt.want == "") != (err == nil) {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestFetchOIDCConfigurationSkipsOnlyTheIssuerCheckOnRequest fetches a
// document whose issuer is another host's. SkipIssuerCheck accepts it and
// still applies the other strict checks.
func TestFetchOIDCConfigurationSkipsOnlyTheIssuerCheckOnRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(doc map[string]any)
		want   string
	}{
		{"another issuer", func(d map[string]any) { d["issuer"] = "https://example.com" }, ""},
		{"another issuer, no JWKS URI", func(d map[string]any) {
			d["issuer"] = "https://example.com"
			delete(d, "jwks_uri")
		}, "Missing required configuration metadata: jwks_uri"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := validDocument()
			tt.mutate(doc)
			_, err := oauth.FetchOIDCConfiguration(t.Context(), documentURL(t, doc), oauth.DiscoveryOptions{SkipIssuerCheck: true})
			if got := errorText(err); !strings.Contains(got, tt.want) || (tt.want == "") != (err == nil) {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

// errorText is err's message, or "" for none.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestFetchOIDCConfigurationSkipsStrictChecksOnRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		document string
		want     oauth.OIDCConfiguration
	}{
		{"empty", `{}`, oauth.OIDCConfiguration{}},
		{
			name:     "missing members",
			document: `{"issuer": "https://example.com", "authorization_endpoint": "https://example.com/authorize", "token_endpoint": "https://example.com/oauth/token"}`,
			want:     oauth.OIDCConfiguration{Issuer: "https://example.com", AuthorizationEndpoint: "https://example.com/authorize", TokenEndpoint: "https://example.com/oauth/token"}, //nolint:gosec // G101: endpoint URLs, not credentials
		},
		{"issuer not a URL", `{"issuer": "not-a-url"}`, oauth.OIDCConfiguration{Issuer: "not-a-url"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			configURL, _ := serveDocument(t, http.StatusOK, tt.document)
			config, err := oauth.FetchOIDCConfiguration(t.Context(), configURL, oauth.DiscoveryOptions{SkipStrictChecks: true})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*config, tt.want) {
				t.Errorf("config = %+v, want %+v", *config, tt.want)
			}
		})
	}
}

// faultyIDP is a discovery document URL of an IDP that answers as fault
// says.
func faultyIDP(fault authtest.Fault) func(t *testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		idp := authtest.New()
		t.Cleanup(idp.Close)
		idp.SetFault(fault)
		return idp.ConfigurationURL()
	}
}

// redirectingURL redirects to a valid document.
func redirectingURL(t *testing.T) string {
	t.Helper()
	return redirectingTo(t, documentURL(t, validDocument()))
}

// closedURL is the URL of a server that has stopped.
func closedURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return uniqueURL(srv.URL)
}

// truncatedURL answers with fewer bytes than its Content-Length, and
// closes the connection.
func truncatedURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{\"issuer\"")
		_ = buf.Flush()
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return uniqueURL(srv.URL)
}

// oversizedURL answers with a document of more than a mebibyte.
func oversizedURL(t *testing.T) string {
	t.Helper()
	configURL, _ := serveDocument(t, http.StatusOK, `{"service_documentation": "`+strings.Repeat("a", 1<<20)+`"}`)
	return configURL
}

// statusURL answers a valid document with status.
func statusURL(status int) func(t *testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		body, _ := json.Marshal(validDocument())
		configURL, _ := serveDocument(t, status, string(body))
		return configURL
	}
}

func TestFetchOIDCConfigurationReportsFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		url  func(t *testing.T) string
		opts oauth.DiscoveryOptions
		want string
	}{
		{"server error", faultyIDP(authtest.ServerError), oauth.DiscoveryOptions{}, "status 500"},
		{"not found", statusURL(http.StatusNotFound), oauth.DiscoveryOptions{}, "status 404"},
		{"not JSON", faultyIDP(authtest.MalformedJSON), oauth.DiscoveryOptions{}, "is not valid"},
		{"not JSON, lenient", faultyIDP(authtest.MalformedJSON), oauth.DiscoveryOptions{SkipStrictChecks: true}, "is not valid"},
		{"redirect", redirectingURL, oauth.DiscoveryOptions{}, "status 302"},
		{"unreachable", closedURL, oauth.DiscoveryOptions{}, "unable to get OIDC configuration"},
		{"slower than the timeout", faultyIDP(authtest.Slow), oauth.DiscoveryOptions{Timeout: time.Millisecond}, "context deadline exceeded"},
		{"cut short", truncatedURL, oauth.DiscoveryOptions{}, "unexpected EOF"},
		{"too large", oversizedURL, oauth.DiscoveryOptions{}, "larger than 1048576 bytes"},
		{"not a URL", func(*testing.T) string { return "http://[::1" }, oauth.DiscoveryOptions{}, "unable to get OIDC configuration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			config, err := oauth.FetchOIDCConfiguration(t.Context(), tt.url(t), tt.opts)
			if config != nil || !strings.Contains(errorText(err), tt.want) {
				t.Errorf("FetchOIDCConfiguration = %v, %v; want an error with %q", config, err, tt.want)
			}
		})
	}
}

func TestFetchOIDCConfigurationAcceptsAnySuccessStatus(t *testing.T) {
	t.Parallel()
	// Python's raise_for_status refuses only statuses outside 2xx.
	config, err := oauth.FetchOIDCConfiguration(t.Context(), statusURL(http.StatusNonAuthoritativeInfo)(t), oauth.DiscoveryOptions{})
	if err != nil || config.TokenEndpoint != "https://example.com/oauth/token" {
		t.Errorf("FetchOIDCConfiguration = %v, %v", config, err)
	}
}

func TestFetchOIDCConfigurationUsesTheGivenClient(t *testing.T) {
	t.Parallel()
	// A client that follows redirects reaches the document the default
	// client refuses to follow. The document names the issuer it was
	// redirected to, so the issuer check would refuse it.
	config, err := oauth.FetchOIDCConfiguration(t.Context(), redirectingURL(t), oauth.DiscoveryOptions{HTTPClient: &http.Client{}, SkipIssuerCheck: true})
	if err != nil || config.TokenEndpoint != "https://example.com/oauth/token" {
		t.Errorf("FetchOIDCConfiguration = %v, %v", config, err)
	}
}

func TestFetchOIDCConfigurationCachesADocument(t *testing.T) {
	t.Parallel()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	first, err := oauth.FetchOIDCConfiguration(t.Context(), idp.ConfigurationURL(), oauth.DiscoveryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first.ResponseTypesSupported[0] = "changed"
	first.TokenEndpoint = "changed"
	second, err := oauth.FetchOIDCConfiguration(t.Context(), idp.ConfigurationURL(), oauth.DiscoveryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := idp.Requests(idp.ConfigurationURL()); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
	// Each caller decodes its own copy, so one caller's changes do not
	// reach the next.
	if second.TokenEndpoint != idp.TokenURL() || second.ResponseTypesSupported[0] != "code" {
		t.Errorf("second = %+v", second)
	}
}

func TestFetchOIDCConfigurationDoesNotCacheAFailure(t *testing.T) {
	t.Parallel()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	idp.SetFault(authtest.ServerError)
	if _, err := oauth.FetchOIDCConfiguration(t.Context(), idp.ConfigurationURL(), oauth.DiscoveryOptions{}); err == nil {
		t.Fatal("no error")
	}
	idp.SetFault(authtest.Healthy)
	for range 2 {
		if _, err := oauth.FetchOIDCConfiguration(t.Context(), idp.ConfigurationURL(), oauth.DiscoveryOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := idp.Requests(idp.ConfigurationURL()); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestFetchOIDCConfigurationCachesStrictAndLenientFetchesApart(t *testing.T) {
	t.Parallel()
	configURL, requests := serveDocument(t, http.StatusOK, `{"issuer": "https://example.com"}`)
	if _, err := oauth.FetchOIDCConfiguration(t.Context(), configURL, oauth.DiscoveryOptions{SkipStrictChecks: true}); err != nil {
		t.Fatal(err)
	}
	_, err := oauth.FetchOIDCConfiguration(t.Context(), configURL, oauth.DiscoveryOptions{})
	if !strings.Contains(errorText(err), "Missing required configuration metadata") || requests() != 2 {
		t.Errorf("strict fetch = %v after %d requests", err, requests())
	}
}

func TestFetchOIDCConfigurationKeepsADocumentForFiveMinutes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		later time.Duration
		want  int
	}{
		{0, 1},
		{5*time.Minute - time.Second, 1},
		{5 * time.Minute, 2},
	}
	for _, tt := range tests {
		t.Run(tt.later.String(), func(t *testing.T) {
			t.Parallel()
			configURL, requests := serveDocument(t, http.StatusOK, mustJSON(t, validDocument()))
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			fetchAt := func(at time.Time) {
				t.Helper()
				opts := oauth.DiscoveryOptions{Now: func() time.Time { return at }}
				if _, err := oauth.FetchOIDCConfiguration(t.Context(), configURL, opts); err != nil {
					t.Fatal(err)
				}
			}
			fetchAt(start)
			fetchAt(start.Add(tt.later))
			if got := requests(); got != tt.want {
				t.Errorf("requests = %d, want %d", got, tt.want)
			}
		})
	}
}

// mustJSON encodes v.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// oidcProxyOptions are the options of an OIDC proxy for idp, served at
// http://localhost:8000.
func oidcProxyOptions(idp *authtest.IDP) oauth.OIDCProxyOptions {
	return oauth.OIDCProxyOptions{
		ConfigURL: idp.ConfigurationURL(),
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "upstream-client",
			UpstreamClientSecret: "upstream-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
			JWTSigningKeyBytes:   []byte(proxyKey),
			Consent:              oauth.ConsentDisabled,
			// Most tests register clients with any redirect URI.
			InsecureAllowAnyClientRedirectURI: true,
			Logger:                            quiet,
		},
	}
}

// newOIDCFixture builds an OIDC proxy for a fresh IDP, with mutate
// applied to its options, as a proxyFixture whose helpers drive it.
func newOIDCFixture(t *testing.T, mutate ...func(*oauth.OIDCProxyOptions)) (*proxyFixture, *oauth.OIDCProxy) {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	opts := oidcProxyOptions(idp)
	for _, m := range mutate {
		m(&opts)
	}
	return buildOIDCFixture(t, idp, opts)
}

// buildOIDCFixture builds an OIDC proxy with opts in front of idp.
func buildOIDCFixture(t *testing.T, idp *authtest.IDP, opts oauth.OIDCProxyOptions) (*proxyFixture, *oauth.OIDCProxy) {
	t.Helper()
	proxy, err := oauth.NewOIDCProxy(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	f := &proxyFixture{t: t, idp: idp, proxy: proxy.Proxy, store: opts.Proxy.Store, opts: opts.Proxy}
	f.handler = serveRoutes(proxy.Routes("/mcp"))
	return f, proxy
}

func TestNewOIDCProxyRefusesOptionsBeforeDiscovery(t *testing.T) {
	t.Parallel()
	custom := func(t *testing.T, idp *authtest.IDP) oauth.TokenVerifier {
		t.Helper()
		verifier, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: idp.JWKSURI(), Audience: []string{"api"}})
		if err != nil {
			t.Fatal(err)
		}
		return verifier
	}
	tests := []struct {
		name   string
		mutate func(t *testing.T, idp *authtest.IDP, opts *oauth.OIDCProxyOptions)
		want   string
	}{
		{"no config URL", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) { o.ConfigURL = "" }, "Missing required config URL"},
		{"no client ID", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) { o.Proxy.UpstreamClientID = "" }, "Missing required client id"},
		{"no secret or signing key", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
			o.Proxy.UpstreamClientSecret, o.Proxy.JWTSigningKeyBytes = "", nil
		}, "Either UpstreamClientSecret or a JWT signing key must be provided"},
		{"no base URL", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) { o.Proxy.BaseURL = "" }, "Missing required base URL"},
		{"algorithm with a custom verifier", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			o.Proxy.TokenVerifier, o.Algorithm = custom(t, idp), "RS256"
		}, "Cannot specify Algorithm when providing a custom TokenVerifier"},
		{"required scopes with a custom verifier", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			o.Proxy.TokenVerifier, o.RequiredScopes = custom(t, idp), []string{}
		}, "Cannot specify RequiredScopes when providing a custom TokenVerifier"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idp := authtest.New()
			t.Cleanup(idp.Close)
			opts := oidcProxyOptions(idp)
			tt.mutate(t, idp, &opts)
			proxy, err := oauth.NewOIDCProxy(t.Context(), opts)
			if proxy != nil || !strings.Contains(errorText(err), tt.want) {
				t.Errorf("NewOIDCProxy = %v, %v; want %q", proxy, err, tt.want)
			}
			if got := idp.Requests(idp.ConfigurationURL()); got != 0 {
				t.Errorf("discovery requests = %d, want 0", got)
			}
		})
	}
}

func TestNewOIDCProxyAcceptsASigningKeyInPlaceOfASecret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*oauth.OIDCProxyOptions)
	}{
		{"key", func(o *oauth.OIDCProxyOptions) {
			o.Proxy.UpstreamClientSecret, o.Proxy.JWTSigningKeyBytes = "", nil
			o.Proxy.JWTSigningKey = proxySigningKey
		}},
		{"key bytes", func(o *oauth.OIDCProxyOptions) {
			o.Proxy.UpstreamClientSecret = ""
			o.Proxy.JWTSigningKeyBytes = []byte("0123456789abcdef0123456789abcdef")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, proxy := newOIDCFixture(t, tt.mutate)
			if proxy.Configuration == nil {
				t.Error("no configuration")
			}
		})
	}
}

// serveIDPDocument serves idp's discovery document with mutate applied,
// at idp's discovery URL, for opts.
func serveIDPDocument(t *testing.T, idp *authtest.IDP, opts *oauth.OIDCProxyOptions, mutate func(doc map[string]any)) {
	t.Helper()
	doc := map[string]any{
		"issuer":                                idp.URL,
		"authorization_endpoint":                idp.AuthorizeURL(),
		"token_endpoint":                        idp.TokenURL(),
		"revocation_endpoint":                   idp.RevocationURL(),
		"jwks_uri":                              idp.JWKSURI(),
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	}
	mutate(doc)
	opts.ConfigURL, opts.Discovery = servedAs(t, idp.URL, mustJSON(t, doc))
}

// errVerifierRefused is the error a test's NewTokenVerifier returns.
var errVerifierRefused = errors.New("verifier refused")

func TestNewOIDCProxyReportsFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(t *testing.T, idp *authtest.IDP, opts *oauth.OIDCProxyOptions)
		want   string
	}{
		{"discovery fails", func(_ *testing.T, idp *authtest.IDP, _ *oauth.OIDCProxyOptions) {
			idp.SetFault(authtest.ServerError)
		}, "status 500"},
		{"document fails the strict checks", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			serveIDPDocument(t, idp, o, func(d map[string]any) { delete(d, "jwks_uri") })
		}, "Missing required configuration metadata: jwks_uri"},
		{"lenient document without a token endpoint", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			serveIDPDocument(t, idp, o, func(d map[string]any) { delete(d, "token_endpoint") })
			o.Discovery.SkipStrictChecks = true
		}, "Missing required OIDC endpoints"},
		{"lenient document without an authorization endpoint", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			serveIDPDocument(t, idp, o, func(d map[string]any) { delete(d, "authorization_endpoint") })
			o.Discovery.SkipStrictChecks = true
		}, "Missing required OIDC endpoints"},
		{"lenient document without an issuer", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			serveIDPDocument(t, idp, o, func(d map[string]any) { delete(d, "issuer") })
			o.Discovery.SkipStrictChecks = true
		}, "names no issuer"},
		{"lenient document without a JWKS URI", func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
			t.Helper()
			serveIDPDocument(t, idp, o, func(d map[string]any) { delete(d, "jwks_uri") })
			o.Discovery.SkipStrictChecks = true
		}, "either PublicKey or JWKSURI must be provided"},
		{"algorithm the JWKS cannot verify", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
			o.Algorithm = "HS256"
		}, "symmetric HS* algorithms cannot be used with JWKSURI"},
		{"verifier hook fails", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
			o.NewTokenVerifier = func(*oauth.OIDCConfiguration, auth.JWTOptions) (oauth.TokenVerifier, error) {
				return nil, errVerifierRefused
			}
		}, "verifier refused"},
		{"proxy options fail", func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
			o.Proxy.Store = nil
		}, "Store is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idp := authtest.New()
			t.Cleanup(idp.Close)
			opts := oidcProxyOptions(idp)
			tt.mutate(t, idp, &opts)
			proxy, err := oauth.NewOIDCProxy(t.Context(), opts)
			if proxy != nil || !strings.Contains(errorText(err), tt.want) {
				t.Errorf("NewOIDCProxy = %v, %v; want %q", proxy, err, tt.want)
			}
		})
	}
}

func TestNewOIDCProxyUsesTheDiscoveredEndpoints(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		mutate     func(doc map[string]any)
		wantRoutes []string
		wantDocs   string
	}{
		{
			name:       "revocation and documentation",
			mutate:     func(d map[string]any) { d["service_documentation"] = "https://idp.example/docs" },
			wantRoutes: []string{"/.well-known/oauth-authorization-server", "/authorize", "/token", "/register", "/revoke", "/.well-known/oauth-protected-resource/mcp", "/auth/callback"},
			wantDocs:   "https://idp.example/docs",
		},
		{
			name:       "no revocation endpoint",
			mutate:     func(d map[string]any) { delete(d, "revocation_endpoint") },
			wantRoutes: []string{"/.well-known/oauth-authorization-server", "/authorize", "/token", "/register", "/.well-known/oauth-protected-resource/mcp", "/auth/callback"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idp := authtest.New()
			t.Cleanup(idp.Close)
			opts := oidcProxyOptions(idp)
			serveIDPDocument(t, idp, &opts, tt.mutate)
			f, proxy := buildOIDCFixture(t, idp, opts)
			var paths []string
			for _, r := range proxy.Routes("/mcp") {
				paths = append(paths, r.Path)
			}
			if !slices.Equal(paths, tt.wantRoutes) {
				t.Errorf("routes = %v, want %v", paths, tt.wantRoutes)
			}
			var metadata struct {
				ServiceDocumentation string `json:"service_documentation"`
			}
			rec := f.do(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
			if err := json.Unmarshal(rec.Body.Bytes(), &metadata); err != nil || metadata.ServiceDocumentation != tt.wantDocs {
				t.Errorf("metadata = %s", rec.Body.String())
			}
			// The proxy sends the user to the discovered authorization
			// endpoint, and redeems the code at the discovered token
			// endpoint.
			if _, tokens := f.login(); f.verify(tokens.AccessToken) != "alice" {
				t.Errorf("tokens = %s", tokens.raw)
			}
		})
	}
}

func TestOIDCProxyVerifiesTheProvidersTokens(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tokens authtest.TokenOptions
		mutate func(*oauth.OIDCProxyOptions)
		want   string
	}{
		{"access token", authtest.TokenOptions{}, func(*oauth.OIDCProxyOptions) {}, "alice"},
		{"access token for the audience", authtest.TokenOptions{Audience: "https://api.example.com"}, func(o *oauth.OIDCProxyOptions) {
			o.Audience = "https://api.example.com"
		}, "alice"},
		{"access token for another audience", authtest.TokenOptions{Audience: "https://other.example.com"}, func(o *oauth.OIDCProxyOptions) {
			o.Audience = "https://api.example.com"
		}, "refused"},
		{"access token with the required scope", authtest.TokenOptions{}, func(o *oauth.OIDCProxyOptions) {
			o.RequiredScopes = []string{"read"}
		}, "alice"},
		{"access token without the required scope", authtest.TokenOptions{Scope: "write"}, func(o *oauth.OIDCProxyOptions) {
			o.RequiredScopes = []string{"read"}
		}, "refused"},
		{"access token signed with another algorithm", authtest.TokenOptions{}, func(o *oauth.OIDCProxyOptions) {
			o.Algorithm = "RS512"
		}, "refused"},
		// The ID token names the client as its audience, whatever the
		// access token names.
		{"ID token", authtest.TokenOptions{Audience: "https://other.example.com"}, func(o *oauth.OIDCProxyOptions) {
			o.Audience, o.VerifyIDToken = "https://api.example.com", true
		}, "alice"},
		{"ID token with the required scope", authtest.TokenOptions{}, func(o *oauth.OIDCProxyOptions) {
			o.RequiredScopes, o.VerifyIDToken = []string{"read"}, true
		}, "alice"},
		// The proxy checks the required scopes against the upstream
		// scopes, since an ID token carries none.
		{"ID token without the required scope", authtest.TokenOptions{Scope: "write"}, func(o *oauth.OIDCProxyOptions) {
			o.RequiredScopes, o.VerifyIDToken = []string{"read"}, true
		}, "refused"},
		{"no ID token", authtest.TokenOptions{Extra: map[string]any{"id_token": nil}}, func(o *oauth.OIDCProxyOptions) {
			o.VerifyIDToken = true
		}, "refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, _ := newOIDCFixture(t, tt.mutate)
			f.idp.SetTokenOptions(tt.tokens)
			_, tokens := f.login()
			if got := f.verify(tokens.AccessToken); got != tt.want {
				t.Errorf("verify = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOIDCProxyWarnsWhenTheIDTokenIsMissing(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	f, _ := newOIDCFixture(t, func(o *oauth.OIDCProxyOptions) {
		o.VerifyIDToken = true
		o.Proxy.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})
	f.idp.SetTokenOptions(authtest.TokenOptions{Extra: map[string]any{"id_token": nil}})
	_, tokens := f.login()
	f.verify(tokens.AccessToken)
	if !strings.Contains(logs.String(), "no id_token found in upstream token response") {
		t.Errorf("logs = %s", logs.String())
	}
}

// formRecorder records the forms the proxy posts to the upstream
// provider, on their way through a real transport.
type formRecorder struct {
	mu    sync.Mutex
	forms map[string]url.Values
}

func (r *formRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		form, _ := url.ParseQuery(string(body))
		r.mu.Lock()
		r.forms[req.URL.Path] = form
		r.mu.Unlock()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (r *formRecorder) form(path string) url.Values {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.forms[path]
}

func TestOIDCProxySendsTheAudienceUpstream(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		mutate        func(*oauth.OIDCProxyOptions)
		wantAuthorize map[string]string
		wantToken     map[string]string
	}{
		{
			name:          "audience",
			mutate:        func(o *oauth.OIDCProxyOptions) { o.Audience = "https://api.example.com" },
			wantAuthorize: map[string]string{"audience": "https://api.example.com"},
			wantToken:     map[string]string{"audience": "https://api.example.com"},
		},
		{
			name: "extra authorize parameters",
			mutate: func(o *oauth.OIDCProxyOptions) {
				o.Proxy.ExtraAuthorizeParams = map[string]string{"prompt": "consent", "access_type": "offline"}
			},
			wantAuthorize: map[string]string{"prompt": "consent", "access_type": "offline", "audience": ""},
			wantToken:     map[string]string{"audience": ""},
		},
		{
			name: "extra token parameters",
			mutate: func(o *oauth.OIDCProxyOptions) {
				o.Proxy.ExtraTokenParams = map[string]string{"custom_param": "custom_value"}
			},
			wantAuthorize: map[string]string{"custom_param": "", "audience": ""},
			wantToken:     map[string]string{"custom_param": "custom_value", "audience": ""},
		},
		{
			name: "extra parameters override the audience",
			mutate: func(o *oauth.OIDCProxyOptions) {
				o.Audience = "original-audience"
				o.Proxy.ExtraAuthorizeParams = map[string]string{"prompt": "consent", "audience": "overridden-audience"}
				o.Proxy.ExtraTokenParams = map[string]string{"custom": "value"}
			},
			wantAuthorize: map[string]string{"prompt": "consent", "audience": "overridden-audience"},
			wantToken:     map[string]string{"custom": "value", "audience": "original-audience"},
		},
		{
			name: "audience with a custom verifier",
			mutate: func(o *oauth.OIDCProxyOptions) {
				o.Audience = "https://api.example.com"
				o.Proxy.TokenVerifier = must(auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: "https://idp.example/jwks", Logger: quiet}))
			},
			wantAuthorize: map[string]string{"audience": "https://api.example.com"},
			wantToken:     map[string]string{"audience": "https://api.example.com"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recorder := &formRecorder{forms: map[string]url.Values{}}
			f, _ := newOIDCFixture(t, tt.mutate, func(o *oauth.OIDCProxyOptions) {
				o.Proxy.HTTPClient = &http.Client{Transport: recorder}
			})
			clientID := f.registerClient()
			authorize := f.upstreamRedirect(clientID).Query()
			for name, want := range tt.wantAuthorize {
				if got := authorize.Get(name); got != want {
					t.Errorf("authorize %s = %q, want %q", name, got, want)
				}
			}
			f.exchange(clientID, f.code(clientID))
			token := recorder.form("/token")
			for name, want := range tt.wantToken {
				if got := token.Get(name); got != want {
					t.Errorf("token %s = %q, want %q", name, got, want)
				}
			}
		})
	}
}

// must returns v, and panics on err, for setup that cannot fail.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestNewOIDCProxyLeavesTheCallersParametersAlone(t *testing.T) {
	t.Parallel()
	params := map[string]string{"prompt": "consent"}
	newOIDCFixture(t, func(o *oauth.OIDCProxyOptions) {
		o.Audience = "https://api.example.com"
		o.Proxy.ExtraAuthorizeParams = params
	})
	if want := map[string]string{"prompt": "consent"}; !maps.Equal(params, want) {
		t.Errorf("params = %v, want %v", params, want)
	}
}

// jwksVerifier is a verifier of idp's tokens with required scopes.
func jwksVerifier(t *testing.T, idp *authtest.IDP, scopes ...string) oauth.TokenVerifier {
	t.Helper()
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{JWKSURI: idp.JWKSURI(), RequiredScopes: scopes, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

func TestNewOIDCProxyScopes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		mutate        func(*testing.T, *authtest.IDP, *oauth.OIDCProxyOptions)
		wantRequired  []string
		wantSupported []string
	}{
		{
			name: "valid scopes widen the advertised set",
			mutate: func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
				o.RequiredScopes = []string{"openid"}
				o.Proxy.ValidScopes = []string{"openid", "email", "calendar"}
			},
			wantRequired:  []string{"openid"},
			wantSupported: []string{"openid", "email", "calendar"},
		},
		{
			name: "valid scopes default to the required scopes",
			mutate: func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
				o.RequiredScopes = []string{"read", "write"}
			},
			wantRequired:  []string{"read", "write"},
			wantSupported: []string{"read", "write"},
		},
		{
			name: "custom verifier",
			mutate: func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
				t.Helper()
				o.Proxy.TokenVerifier = jwksVerifier(t, idp, "read")
				o.Proxy.ValidScopes = []string{"read", "write", "admin"}
			},
			wantRequired:  []string{"read"},
			wantSupported: []string{"read", "write", "admin"},
		},
		{
			name: "ID tokens",
			mutate: func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
				o.RequiredScopes = []string{"read"}
				o.Proxy.ValidScopes = []string{"read", "write", "admin"}
				o.VerifyIDToken = true
			},
			wantRequired:  []string{"read"},
			wantSupported: []string{"read", "write", "admin"},
		},
		{
			name: "ID tokens without valid scopes",
			mutate: func(_ *testing.T, _ *authtest.IDP, o *oauth.OIDCProxyOptions) {
				o.RequiredScopes = []string{"read"}
				o.VerifyIDToken = true
			},
			wantRequired:  []string{"read"},
			wantSupported: []string{"read"},
		},
		{
			name: "ID tokens with a custom verifier",
			mutate: func(t *testing.T, idp *authtest.IDP, o *oauth.OIDCProxyOptions) {
				t.Helper()
				o.Proxy.TokenVerifier = jwksVerifier(t, idp, "read")
				o.VerifyIDToken = true
			},
			wantRequired:  []string{"read"},
			wantSupported: []string{"read"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			idp := authtest.New()
			t.Cleanup(idp.Close)
			opts := oidcProxyOptions(idp)
			tt.mutate(t, idp, &opts)
			_, proxy := buildOIDCFixture(t, idp, opts)
			if got := proxy.RequiredScopes(); !slices.Equal(got, tt.wantRequired) {
				t.Errorf("RequiredScopes = %v, want %v", got, tt.wantRequired)
			}
			if got := proxy.ScopesSupported(); !slices.Equal(got, tt.wantSupported) {
				t.Errorf("ScopesSupported = %v, want %v", got, tt.wantSupported)
			}
		})
	}
}

func TestNewOIDCProxyGivesTheVerifierHookTheDefaultOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*oauth.OIDCProxyOptions)
		want   func(idp *authtest.IDP) auth.JWTOptions
	}{
		{
			name:   "defaults",
			mutate: func(*oauth.OIDCProxyOptions) {},
			want: func(idp *authtest.IDP) auth.JWTOptions {
				return auth.JWTOptions{JWKSURI: idp.JWKSURI(), Issuer: []string{idp.URL}, Logger: quiet}
			},
		},
		{
			name: "access tokens",
			mutate: func(o *oauth.OIDCProxyOptions) {
				o.Audience, o.Algorithm, o.RequiredScopes = "https://api.example.com", "RS512", []string{"read"}
			},
			want: func(idp *authtest.IDP) auth.JWTOptions {
				return auth.JWTOptions{
					JWKSURI: idp.JWKSURI(), Issuer: []string{idp.URL}, Audience: []string{"https://api.example.com"},
					Algorithm: "RS512", RequiredScopes: []string{"read"}, Logger: quiet,
				}
			},
		},
		{
			name: "ID tokens",
			mutate: func(o *oauth.OIDCProxyOptions) {
				o.Audience, o.RequiredScopes, o.VerifyIDToken = "https://api.example.com", []string{"read"}, true
			},
			want: func(idp *authtest.IDP) auth.JWTOptions {
				return auth.JWTOptions{JWKSURI: idp.JWKSURI(), Issuer: []string{idp.URL}, Audience: []string{"upstream-client"}, Logger: quiet}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var gotConfig *oauth.OIDCConfiguration
			var gotOpts auth.JWTOptions
			f, proxy := newOIDCFixture(t, tt.mutate, func(o *oauth.OIDCProxyOptions) {
				o.NewTokenVerifier = func(config *oauth.OIDCConfiguration, opts auth.JWTOptions) (oauth.TokenVerifier, error) {
					gotConfig, gotOpts = config, opts
					// A verifier that ignores the audience, so the hook's
					// verifier, not the default, decides.
					opts.Audience = nil
					return auth.NewJWTVerifier(opts)
				}
			})
			if gotConfig != proxy.Configuration {
				t.Errorf("config = %p, want the proxy's %p", gotConfig, proxy.Configuration)
			}
			if want := tt.want(f.idp); !reflect.DeepEqual(gotOpts, want) {
				t.Errorf("options = %+v, want %+v", gotOpts, want)
			}
		})
	}
}

func TestOIDCProxyUsesTheVerifierFromTheHook(t *testing.T) {
	t.Parallel()
	f, _ := newOIDCFixture(t, func(o *oauth.OIDCProxyOptions) {
		o.Audience = "https://api.example.com"
		o.NewTokenVerifier = func(_ *oauth.OIDCConfiguration, opts auth.JWTOptions) (oauth.TokenVerifier, error) {
			opts.Audience = nil
			return auth.NewJWTVerifier(opts)
		}
	})
	// The default verifier would refuse the access token, which names no
	// audience.
	_, tokens := f.login()
	if got := f.verify(tokens.AccessToken); got != "alice" {
		t.Errorf("verify = %q, want alice", got)
	}
}

func TestNewOIDCProxyFetchesTheDocumentWithTheDiscoveryOptions(t *testing.T) {
	t.Parallel()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	opts := oidcProxyOptions(idp)
	opts.ConfigURL = redirectingTo(t, idp.ConfigurationURL())
	// The document names the issuer it was redirected to, so the issuer
	// check would refuse it.
	opts.Discovery = oauth.DiscoveryOptions{HTTPClient: &http.Client{}, SkipIssuerCheck: true}
	_, proxy := buildOIDCFixture(t, idp, opts)
	if proxy.Configuration.Issuer != idp.URL {
		t.Errorf("issuer = %q, want %q", proxy.Configuration.Issuer, idp.URL)
	}
}

// redirectingTo redirects every request to target.
func redirectingTo(t *testing.T, target string) string {
	t.Helper()
	srv := httptest.NewServer(http.RedirectHandler(target, http.StatusFound))
	t.Cleanup(srv.Close)
	return uniqueURL(srv.URL)
}

// uniqueURL makes target a URL no other test fetches. The discovery cache
// is the process's and keyed by URL, and a test server can get the port of
// one that has closed, so without it a test could be served another
// test's document.
func uniqueURL(target string) string {
	return target + "?test=" + rand.Text()
}
