package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewInMemoryProvider() {
	provider, err := oauth.NewInMemoryProvider(oauth.Options{
		BaseURL:            "http://localhost:8000",
		ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true, ValidScopes: []string{"read", "write"}},
		Revocation:         true,
		RequiredScopes:     []string{"read"},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the provider's routes.
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server
	// /authorize
	// /token
	// /register
	// /revoke
	// /.well-known/oauth-protected-resource/mcp
}

func ExampleNewProvider() {
	backend := oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})
	provider, err := oauth.NewProvider(backend, oauth.Options{BaseURL: "https://api.example.com"})
	fmt.Println(provider.Issuer(), err)
	_, err = oauth.NewProvider(backend, oauth.Options{BaseURL: "http://api.example.com"})
	fmt.Println(err)
	// Output:
	// https://api.example.com/ <nil>
	// oauth: Issuer URL must be HTTPS
}

func ExampleOptions() {
	// A server whose routes are under /api, discovered at the root.
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{
		BaseURL:   "https://example.com/api",
		IssuerURL: "https://example.com",
	})
	fmt.Println(provider.Issuer())
	fmt.Println(provider.EndpointURL("/token"))
	// Output:
	// https://example.com/
	// https://example.com/api/token
}

func ExampleClientRegistrationOptions() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{
		BaseURL: "http://localhost:8000",
		ClientRegistration: oauth.ClientRegistrationOptions{
			Enabled:            true,
			ValidScopes:        []string{"read", "write"},
			DefaultScopes:      []string{"read"},
			ClientSecretExpiry: 30 * 24 * time.Hour,
		},
	})
	fmt.Println(provider.ScopesSupported())
	// Output:
	// [read write]
}

func ExampleProvider() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{BaseURL: "http://localhost:8000"})
	routes := http.NewServeMux()
	for _, route := range provider.Routes("/mcp") {
		routes.Handle(route.Path, route.Handler)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var metadata map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &metadata)
	fmt.Println(metadata["token_endpoint"])
	// Output:
	// http://localhost:8000/token
}

func ExampleProvider_Issuer() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{BaseURL: "http://LOCALHOST:8000"})
	fmt.Println(provider.Issuer())
	// Output:
	// http://localhost:8000/
}

func ExampleProvider_EndpointURL() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{BaseURL: "https://example.com/api/"})
	fmt.Println(provider.EndpointURL("/authorize"))
	// Output:
	// https://example.com/api/authorize
}

func ExampleProvider_VerifyToken() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{})
	_, err := provider.VerifyToken(context.Background(), "not-issued")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output:
	// true
}

func ExampleProvider_ScopesSupported() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{RequiredScopes: []string{"read"}})
	fmt.Println(provider.ScopesSupported())
	// Output:
	// [read]
}

func ExampleProvider_Routes() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{BaseURL: "http://localhost:8000"})
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server
	// /authorize
	// /token
	// /.well-known/oauth-protected-resource/mcp
}

func ExampleProvider_WellKnownRoutes() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{BaseURL: "https://example.com/api", IssuerURL: "https://example.com/api"})
	for _, route := range provider.WellKnownRoutes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server/api
	// /.well-known/openid-configuration/api
	// /.well-known/openid-configuration
	// /.well-known/oauth-protected-resource/api/mcp
}

// exampleFlow registers a public client and runs the authorization code
// flow against provider's routes, returning the token response.
func exampleFlow(provider *oauth.Provider) string {
	routes := http.NewServeMux()
	for _, route := range provider.Routes("/mcp") {
		routes.Handle(route.Path, route.Handler)
	}
	send := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	reg := send(httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/register", strings.NewReader(
		`{"redirect_uris": ["http://localhost:3000/callback"], "token_endpoint_auth_method": "none", "scope": "read"}`)))
	var client struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(reg.Body.Bytes(), &client)
	verifier := strings.Repeat("v", 43)
	authorize := send(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/authorize?"+url.Values{
		"response_type":  {"code"},
		"client_id":      {client.ClientID},
		"redirect_uri":   {"http://localhost:3000/callback"},
		"code_challenge": {challengeOf(verifier)},
		"scope":          {"read"},
	}.Encode(), nil))
	location, _ := url.Parse(authorize.Header().Get("Location"))
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {client.ClientID},
		"code":          {location.Query().Get("code")},
		"redirect_uri":  {"http://localhost:3000/callback"},
		"code_verifier": {verifier},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return send(req).Body.String()
}

func ExampleBackend() {
	// A Backend decides what an authorization request leads to; the
	// provider's handlers check each request before they call it.
	var backend oauth.Backend = oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})
	provider, _ := oauth.NewProvider(backend, oauth.Options{
		BaseURL:            "http://localhost:8000",
		ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true},
	})
	var tokens map[string]any
	_ = json.Unmarshal([]byte(exampleFlow(provider)), &tokens)
	fmt.Println(tokens["token_type"], tokens["scope"], tokens["expires_in"])
	// Output:
	// Bearer read 3600
}

// noAdminBackend is a backend that never grants the admin scope. It
// stores clients, codes, and tokens in a StoreBackend and takes the
// defaults for the methods it leaves out from BaseBackend.
type noAdminBackend struct {
	oauth.BaseBackend
	*oauth.StoreBackend
}

func (b noAdminBackend) Authorize(ctx context.Context, client *oauth.Client, params oauth.AuthorizationParams) (string, error) {
	if slices.Contains(params.Scopes, "admin") {
		return "", &oauth.AuthorizeError{Code: "access_denied", Description: "admin is not granted here"}
	}
	return b.StoreBackend.Authorize(ctx, client, params)
}

func ExampleBaseBackend() {
	backend := noAdminBackend{StoreBackend: oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})}
	_ = backend.RegisterClient(context.Background(), &oauth.Client{
		ClientID:                "client-1",
		RedirectURIs:            []string{"http://localhost:3000/callback"},
		TokenEndpointAuthMethod: "none",
		Scope:                   "read admin",
	})
	provider, _ := oauth.NewProvider(backend, oauth.Options{BaseURL: "http://localhost:8000"})
	routes := http.NewServeMux()
	for _, route := range provider.Routes("/mcp") {
		routes.Handle(route.Path, route.Handler)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/authorize?"+url.Values{
		"response_type":  {"code"},
		"client_id":      {"client-1"},
		"redirect_uri":   {"http://localhost:3000/callback"},
		"code_challenge": {challengeOf(strings.Repeat("v", 43))},
		"scope":          {"read admin"},
		"state":          {"xyz"},
	}.Encode(), nil))
	fmt.Println(rec.Code, rec.Header().Get("Location"))
	// Output:
	// 302 http://localhost:3000/callback?error=access_denied&error_description=admin+is+not+granted+here&state=xyz&iss=http%3A%2F%2Flocalhost%3A8000%2F
}

func ExampleBaseBackend_ExchangeIdentityAssertion() {
	_, err := oauth.BaseBackend{}.ExchangeIdentityAssertion(context.Background(), &oauth.Client{}, oauth.IdentityAssertionParams{})
	fmt.Println(err)
	// Output:
	// oauth: unsupported_grant_type: The JWT bearer grant is not supported by this authorization server
}
