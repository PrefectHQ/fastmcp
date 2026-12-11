package providers_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

// quiet discards the warnings providers log about their test options.
var quiet = slog.New(slog.DiscardHandler)

// proxyKey is a JWT signing key for the test proxies, given as bytes so
// that no test runs the million-round PBKDF2 a string key needs.
const proxyKey = "2xoTorDFH12mTI5ip81htH7vx4LuwGHGDy7uSig-WvA="

// A vendorIDP serves a vendor's recorded discovery document in front of an
// authtest.IDP. Every URL in the document is moved to the vendorIDP's own
// server, under a path unique to it, and requests to the document's
// authorization, token, revocation, introspection, and JWKS endpoints go
// to the IDP's. The issuer's host becomes the server's root, and every
// other host a path below it, so a document that names several hosts, as
// Google's does, still works.
type vendorIDP struct {
	*authtest.IDP
	// Base is where the vendor's issuer host now is, such as
	// http://127.0.0.1:1234/abc.
	Base string
	// Issuer is the document's issuer, moved.
	Issuer string
	// Doc is the document, moved.
	Doc map[string]any

	// vendorHost is the issuer's host before it was moved.
	vendorHost string
	srv        *httptest.Server
	routes     map[string]string
	extra      map[string]http.Handler
}

// endpointTargets are the members of a discovery document the IDP answers,
// and the IDP's path for each.
var endpointTargets = map[string]string{
	"authorization_endpoint": "/authorize",
	"token_endpoint":         "/token",
	"revocation_endpoint":    "/revoke",
	"introspection_endpoint": "/introspect",
	"jwks_uri":               "/jwks",
}

// newVendorIDP starts a vendorIDP for testdata/<name>.json, a vendor's
// discovery document as it served it. Its tokens name the moved issuer.
func newVendorIDP(t *testing.T, name string) *vendorIDP {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".json")) //nolint:gosec // G304: a test's own testdata file
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	issuer, _ := doc["issuer"].(string)
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Host == "" {
		t.Fatalf("testdata/%s.json has no issuer URL: %q", name, issuer)
	}
	v := &vendorIDP{IDP: authtest.New(), vendorHost: parsed.Host, routes: map[string]string{}, extra: map[string]http.Handler{}}
	t.Cleanup(v.Close)
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(v.srv.Close)
	// The discovery cache in package oauth is keyed by URL, and a later
	// server can get the port of one that closed, so each vendorIDP's
	// paths start with a segment of its own.
	v.Base = v.srv.URL + "/" + strings.ToLower(rand.Text()[:8])
	v.Doc, _ = moveURLs(doc, parsed.Host, v.Base).(map[string]any)
	v.Issuer, _ = v.Doc["issuer"].(string)
	for member, target := range endpointTargets {
		if moved, ok := v.Doc[member].(string); ok {
			u, _ := url.Parse(moved)
			v.routes[u.Path] = target
		}
	}
	v.SetTokenOptions(authtest.TokenOptions{})
	return v
}

// moveURLs returns value with every https URL moved under base: the
// issuer's host to base itself, and any other host to base/_/host.
func moveURLs(value any, issuerHost, base string) any {
	switch v := value.(type) {
	case string:
		rest, ok := strings.CutPrefix(v, "https://")
		if !ok {
			return v
		}
		host, path, found := strings.Cut(rest, "/")
		if found {
			path = "/" + path
		}
		if host == issuerHost {
			return base + path
		}
		return base + "/_/" + host + path
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = moveURLs(item, issuerHost, base)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, item := range v {
			out[k] = moveURLs(item, issuerHost, base)
		}
		return out
	}
	return value
}

// URL returns where a URL of the vendor's, such as
// https://login.microsoftonline.com/common/v2.0/.well-known/openid-configuration,
// is now.
func (v *vendorIDP) URL(vendorURL string) string {
	moved, _ := moveURLs(vendorURL, v.vendorHost, v.Base).(string)
	return moved
}

// SetTokenOptions changes what the token endpoint answers, with the iss
// of its tokens the moved issuer unless opts.Claims names another.
func (v *vendorIDP) SetTokenOptions(opts authtest.TokenOptions) {
	claims := map[string]any{"iss": v.Issuer}
	for k, value := range opts.Claims {
		claims[k] = value
	}
	opts.Claims = claims
	v.IDP.SetTokenOptions(opts)
}

// Token returns a JWT the IDP signs, with iss the moved issuer and an
// hour's exp unless claims names them.
func (v *vendorIDP) Token(claims map[string]any) string {
	all := map[string]any{"iss": v.Issuer, "exp": float64(4102444800), "sub": "alice"}
	for k, value := range claims {
		all[k] = value
	}
	return v.IDP.Token(all)
}

// Handle serves handler at a path below Base, such as a userinfo
// endpoint.
func (v *vendorIDP) Handle(path string, handler http.Handler) {
	u, _ := url.Parse(v.Base + path)
	v.extra[u.Path] = handler
}

// serve answers a request to a moved URL.
func (v *vendorIDP) serve(w http.ResponseWriter, r *http.Request) {
	if h, ok := v.extra[r.URL.Path]; ok {
		h.ServeHTTP(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration") || strings.HasSuffix(r.URL.Path, "/.well-known/oauth-authorization-server") || strings.Contains(r.URL.Path, "/.well-known/openid-configuration/") || strings.Contains(r.URL.Path, "/.well-known/oauth-authorization-server/") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v.Doc)
		return
	}
	target, ok := v.routes[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	idp, _ := url.Parse(v.IDP.URL)
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(idp)
		pr.Out.URL.Path = target
		pr.Out.URL.RawPath = ""
	}}
	proxy.ServeHTTP(w, r)
}

// errNetworkDown is the error refusingClient fails with.
var errNetworkDown = errors.New("network is down")

// refusingClient fails every request, as a network that is down does. A
// closed test server is no substitute, since a test running alongside can
// get its port.
var refusingClient = &http.Client{Transport: refusingTransport{}}

type refusingTransport struct{}

func (refusingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errNetworkDown
}

// testRedirect is where the test clients' codes go, and testVerifier
// their PKCE verifier.
const (
	testRedirect = "http://localhost:3000/callback"
	testVerifier = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// proxyOptions are options for a test proxy in front of v: no consent
// page, clients redirecting to localhost, and an in-memory store.
func proxyOptions() oauth.ProxyOptions {
	return oauth.ProxyOptions{
		UpstreamClientID:          "upstream-client",
		UpstreamClientSecret:      "upstream-secret",
		BaseURL:                   "http://localhost:8000",
		Store:                     store.NewMemory(),
		JWTSigningKeyBytes:        []byte(proxyKey),
		Consent:                   oauth.ConsentExternal,
		AllowedClientRedirectURIs: []string{"http://localhost:*"},
		Logger:                    quiet,
	}
}

// A routeServer serves an AuthProvider's routes for an MCP endpoint at
// /mcp from http://localhost:8000.
type routeServer struct {
	t        *testing.T
	provider fastmcp.AuthProvider
	routes   map[string]http.Handler
}

func newRouteServer(t *testing.T, provider fastmcp.AuthProvider) *routeServer {
	t.Helper()
	s := &routeServer{t: t, provider: provider, routes: map[string]http.Handler{}}
	for _, r := range provider.Routes("/mcp") {
		if _, taken := s.routes[r.Path]; !taken {
			s.routes[r.Path] = r.Handler
		}
	}
	return s
}

// do sends a request. A body of url.Values is sent as a form, and a
// string as JSON.
func (s *routeServer) do(method, target string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var reader io.Reader = strings.NewReader("")
	contentType := ""
	switch b := body.(type) {
	case url.Values:
		reader, contentType = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	case string:
		reader, contentType = strings.NewReader(b), "application/json"
	}
	req := httptest.NewRequestWithContext(s.t.Context(), method, "http://localhost:8000"+target, reader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	path, _, _ := strings.Cut(target, "?")
	h, ok := s.routes[path]
	if !ok {
		rec.WriteHeader(http.StatusNotFound)
		return rec
	}
	h.ServeHTTP(rec, req)
	return rec
}

// getJSON GETs target and decodes its JSON body.
func (s *routeServer) getJSON(target string) map[string]any {
	s.t.Helper()
	rec := s.do(http.MethodGet, target, nil)
	var body map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		s.t.Fatalf("GET %s = %d %s", target, rec.Code, rec.Body.String())
	}
	return body
}

// upstreamAuthorize registers a client, sends its authorization request,
// and returns the upstream authorization URL the proxy redirects to.
func (s *routeServer) upstreamAuthorize(extra url.Values) (clientID string, upstream *url.URL) {
	s.t.Helper()
	rec := s.do(http.MethodPost, "/register", `{"redirect_uris": ["`+testRedirect+`"]}`)
	var client struct {
		ClientID string `json:"client_id"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &client) != nil {
		s.t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	sum := sha256.Sum256([]byte(testVerifier))
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {client.ClientID},
		"redirect_uri":          {testRedirect},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {"client-state"},
	}
	for k, vs := range extra {
		query[k] = vs
	}
	rec = s.do(http.MethodGet, "/authorize?"+query.Encode(), nil)
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil {
		s.t.Fatalf("authorize = %d %s", rec.Code, rec.Body.String())
	}
	return client.ClientID, location
}

// tokenResponse is a token endpoint's answer.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	status       int
	raw          string
}

// login runs an authorization through the upstream identity provider and
// redeems the code, as an MCP client does.
func (s *routeServer) login(extra url.Values) tokenResponse {
	s.t.Helper()
	clientID, upstream := s.upstreamAuthorize(extra)
	noRedirects := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(s.t.Context(), http.MethodGet, upstream.String(), http.NoBody)
	if err != nil {
		s.t.Fatal(err)
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	callback, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		s.t.Fatalf("upstream authorize = %d %v", resp.StatusCode, err)
	}
	rec := s.do(http.MethodGet, callback.RequestURI(), nil)
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil || location.Query().Get("code") == "" {
		s.t.Fatalf("callback = %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	rec = s.do(http.MethodPost, "/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {location.Query().Get("code")},
		"redirect_uri":  {testRedirect},
		"code_verifier": {testVerifier},
	})
	tokens := tokenResponse{status: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokens)
	return tokens
}

// verify reports what provider makes of token: its subject, "refused",
// or the error that is not a refusal.
func verify(provider interface {
	VerifyToken(context.Context, string) (*fastmcp.VerifiedToken, error)
}, token string,
) string {
	verified, err := provider.VerifyToken(context.Background(), token)
	switch {
	case errors.Is(err, fastmcp.ErrInvalidToken):
		return "refused"
	case err != nil:
		return "error: " + err.Error()
	}
	return verified.Subject
}
