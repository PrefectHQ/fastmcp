package oauth_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleConsentPage() {
	proxy, err := oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		Store:                         store.NewMemory(),
		// Consent is left at ConsentRequired: the user approves each
		// client, and the redirect URI its code goes to, on this page.
		ConsentPage: oauth.ConsentPage{
			ServerName:       "Notes",
			ServerWebsiteURL: "https://notes.example.com",
		},
	})
	if err != nil {
		panic(err)
	}
	for _, route := range proxy.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server
	// /authorize
	// /token
	// /register
	// /.well-known/oauth-protected-resource/mcp
	// /auth/callback
	// /consent
}

func ExampleIdentityAssertion() {
	proxy, err := oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		Store:                         store.NewMemory(),
		IdentityAssertion: &oauth.IdentityAssertion{
			// The enterprise identity provider that issues ID-JAGs. Its
			// keys are found through its discovery document.
			TrustedIssuers:    []string{"https://login.acme.example"},
			RequiredScopes:    []string{"notes:read"},
			AccessTokenExpiry: 5 * time.Minute,
		},
	})
	if err != nil {
		panic(err)
	}
	// The metadata advertises the JWT bearer grant.
	for _, route := range proxy.Routes("/mcp") {
		if route.Path != "/.well-known/oauth-authorization-server" {
			continue
		}
		rec := httptest.NewRecorder()
		route.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, route.Path, http.NoBody))
		var metadata struct {
			GrantTypes []string `json:"grant_types_supported"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &metadata)
		fmt.Println(metadata.GrantTypes)
	}
	// Output: [authorization_code refresh_token urn:ietf:params:oauth:grant-type:jwt-bearer]
}
