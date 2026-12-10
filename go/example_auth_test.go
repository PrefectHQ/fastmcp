package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/client"
)

// bearer is an HTTP transport that sends a bearer token with each request.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func ExampleWithAuth() {
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {ClientID: "alice"},
	}}
	s := fastmcp.New("notes", fastmcp.WithAuth(verifier))
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		token, _ := fastmcp.AccessToken(ctx)
		return token.ClientID, nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearer("dev-token")}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: alice
}

func ExampleAuth() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		token, _ := fastmcp.AccessToken(ctx)
		return token.ClientID, nil
	})
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {ClientID: "alice"},
	}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearer("dev-token")}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: alice
}

// challenge sends url a POST with no token and returns the status and the
// WWW-Authenticate challenge of the response.
func challenge(url string) (status, header string) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	return resp.Status, resp.Header.Get("WWW-Authenticate")
}

func ExampleAuth_challenge() {
	verifier := &auth.StaticTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: []string{"notes:read"}},
		Tokens:           map[string]auth.StaticToken{"dev-token": {ClientID: "alice", Scopes: []string{"notes:read"}}},
	}
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        verifier,
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})
	if err != nil {
		panic(err)
	}
	web := httptest.NewServer(fastmcp.New("notes").Handler(fastmcp.Auth(provider)))
	defer web.Close()

	status, header := challenge(web.URL)
	fmt.Println(status)
	fmt.Println(header)
	// Output:
	// 401 Unauthorized
	// Bearer scope="notes:read", resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"
}

func ExampleAccessToken() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "delete_note", func(ctx context.Context, _ struct{}) (string, error) {
		token, ok := fastmcp.AccessToken(ctx)
		if !ok || !slices.Contains(token.Scopes, "notes:write") {
			return "", errors.New("deleting a note needs the notes:write scope")
		}
		return "deleted by " + token.Subject, nil
	})
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {ClientID: "cli", Subject: "alice", Scopes: []string{"notes:read", "notes:write"}},
	}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearer("dev-token")}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	got, err := client.CallToolAs[string](ctx, c, "delete_note", nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: deleted by alice
}

// get fetches url and returns its body.
func get(url string) string {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		panic(err)
	}
	return string(body)
}

// remoteProvider returns a provider whose tokens login.example.com issues,
// for a server at api.example.com.
func remoteProvider() fastmcp.AuthProvider {
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        &auth.StaticTokenVerifier{},
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})
	if err != nil {
		panic(err)
	}
	return provider
}

func ExampleAuthRoutes() {
	provider := remoteProvider()
	mux := http.NewServeMux()
	mux.Handle("/mcp", fastmcp.New("notes").Handler(fastmcp.Auth(provider)))
	mux.Handle("/.well-known/", fastmcp.AuthRoutes(provider, "/mcp"))
	web := httptest.NewServer(mux)
	defer web.Close()

	fmt.Println(get(web.URL + "/.well-known/oauth-protected-resource/mcp"))
	// Output: {"resource":"https://api.example.com/mcp","authorization_servers":["https://login.example.com"],"scopes_supported":[],"bearer_methods_supported":["header"]}
}

func ExampleMCPPath() {
	provider := remoteProvider()
	mux := http.NewServeMux()
	mux.Handle("/api/mcp", fastmcp.New("notes").Handler(fastmcp.Auth(provider), fastmcp.MCPPath("/api/mcp")))
	mux.Handle("/.well-known/", fastmcp.AuthRoutes(provider, "/api/mcp"))
	web := httptest.NewServer(mux)
	defer web.Close()

	_, header := challenge(web.URL + "/api/mcp")
	fmt.Println(header)
	// Output: Bearer resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/api/mcp"
}

// apiKeys is a provider that accepts a fixed set of API keys as bearer
// tokens.
type apiKeys struct {
	fastmcp.BaseAuthProvider
	owners map[string]string
}

func (p apiKeys) VerifyToken(_ context.Context, token string) (*fastmcp.VerifiedToken, error) {
	owner, ok := p.owners[token]
	if !ok {
		return nil, fmt.Errorf("unknown API key: %w", fastmcp.ErrInvalidToken)
	}
	return &fastmcp.VerifiedToken{Token: token, ClientID: owner}, nil
}

func ExampleAuthProvider() {
	var provider fastmcp.AuthProvider = apiKeys{owners: map[string]string{"key-1": "billing"}}

	token, err := provider.VerifyToken(context.Background(), "key-1")
	if err != nil {
		panic(err)
	}
	fmt.Println(token.ClientID)
	// Output: billing
}

func ExampleErrInvalidToken() {
	provider := apiKeys{owners: map[string]string{"key-1": "billing"}}

	_, err := provider.VerifyToken(context.Background(), "key-2")
	fmt.Println(errors.Is(err, fastmcp.ErrInvalidToken))
	// Output: true
}

func ExampleVerifiedToken() {
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {
			ClientID:  "cli",
			Subject:   "alice",
			Scopes:    []string{"notes:read"},
			ExpiresAt: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		},
	}}

	token, err := verifier.VerifyToken(context.Background(), "dev-token")
	if err != nil {
		panic(err)
	}
	fmt.Println(token.ClientID, token.Subject, token.Scopes, token.ExpiresAt.Year())
	// Output: cli alice [notes:read] 2030
}

func ExampleAuthRoute() {
	route := fastmcp.AuthRoute{
		Path: "/.well-known/security.txt",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "Contact: mailto:security@example.com")
		}),
	}
	provider := routedProvider{routes: []fastmcp.AuthRoute{route}}
	web := httptest.NewServer(fastmcp.AuthRoutes(provider, "/mcp"))
	defer web.Close()

	fmt.Println(get(web.URL + "/.well-known/security.txt"))
	// Output: Contact: mailto:security@example.com
}

// routedProvider is a provider that serves routes and accepts no token.
type routedProvider struct {
	apiKeys
	routes []fastmcp.AuthRoute
}

func (p routedProvider) Routes(string) []fastmcp.AuthRoute { return p.routes }

func ExampleBaseAuthProvider() {
	provider := apiKeys{BaseAuthProvider: fastmcp.BaseAuthProvider{
		BaseURL: "https://api.example.com",
		Scopes:  []string{"notes:read"},
	}}

	fmt.Println(provider.ResourceURL("/mcp"), provider.RequiredScopes())
	// Output: https://api.example.com/mcp [notes:read]
}

func ExampleBaseAuthProvider_RequiredScopes() {
	b := fastmcp.BaseAuthProvider{Scopes: []string{"notes:read"}}

	fmt.Println(b.RequiredScopes())
	// Output: [notes:read]
}

func ExampleBaseAuthProvider_ScopesSupported() {
	b := fastmcp.BaseAuthProvider{Scopes: []string{"notes:read"}}

	fmt.Println(b.ScopesSupported())
	// Output: [notes:read]
}

func ExampleBaseAuthProvider_ChallengeScopes() {
	b := fastmcp.BaseAuthProvider{Scopes: []string{"notes:read"}}

	fmt.Println(b.ChallengeScopes(nil), b.ChallengeScopes([]string{"notes:write"}))
	// Output: [notes:read] [notes:write]
}

func ExampleBaseAuthProvider_ResourceURL() {
	b := fastmcp.BaseAuthProvider{BaseURL: "HTTPS://API.Example.com:443", ResourceBaseURL: ""}

	fmt.Println(b.ResourceURL("/mcp"))
	// Output: https://api.example.com/mcp
}

func ExampleBaseAuthProvider_Routes() {
	b := fastmcp.BaseAuthProvider{BaseURL: "https://api.example.com"}

	fmt.Println(len(b.Routes("/mcp")))
	// Output: 0
}

func ExampleProtectedResourceMetadataURL() {
	fmt.Println(fastmcp.ProtectedResourceMetadataURL("https://api.example.com/mcp"))
	// Output: https://api.example.com/.well-known/oauth-protected-resource/mcp
}
