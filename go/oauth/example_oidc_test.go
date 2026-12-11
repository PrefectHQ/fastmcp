package oauth_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleOIDCConfiguration() {
	var config oauth.OIDCConfiguration
	err := json.Unmarshal([]byte(`{
		"issuer": "https://accounts.example.com",
		"authorization_endpoint": "https://accounts.example.com/authorize",
		"token_endpoint": "https://accounts.example.com/oauth/token",
		"jwks_uri": "https://accounts.example.com/.well-known/jwks.json",
		"scopes_supported": ["openid", "email", "profile"]
	}`), &config)
	if err != nil {
		panic(err)
	}
	fmt.Println(config.TokenEndpoint)
	fmt.Println(config.ScopesSupported)
	// Output:
	// https://accounts.example.com/oauth/token
	// [openid email profile]
}

func ExampleFetchOIDCConfiguration() {
	idp := authtest.New()
	defer idp.Close()

	config, err := oauth.FetchOIDCConfiguration(context.Background(), idp.ConfigurationURL(), oauth.DiscoveryOptions{})
	if err != nil {
		panic(err)
	}
	fmt.Println(strings.TrimPrefix(config.TokenEndpoint, idp.URL))
	// A second fetch within five minutes is served from the cache.
	_, _ = oauth.FetchOIDCConfiguration(context.Background(), idp.ConfigurationURL(), oauth.DiscoveryOptions{})
	fmt.Println(idp.Requests(idp.ConfigurationURL()))
	// Output:
	// /token
	// 1
}

func ExampleDiscoveryOptions() {
	// A provider whose document lacks members OpenID Connect Discovery
	// requires.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"issuer": "https://legacy.example.com",
			"authorization_endpoint": "https://legacy.example.com/authorize",
			"token_endpoint": "https://legacy.example.com/token",
			"jwks_uri": "https://legacy.example.com/jwks"
		}`))
	}))
	defer srv.Close()

	_, err := oauth.FetchOIDCConfiguration(context.Background(), srv.URL, oauth.DiscoveryOptions{})
	fmt.Println(err)
	config, err := oauth.FetchOIDCConfiguration(context.Background(), srv.URL, oauth.DiscoveryOptions{SkipStrictChecks: true})
	fmt.Println(config.TokenEndpoint, err)
	// Output:
	// oauth: Missing required configuration metadata: response_types_supported
	// https://legacy.example.com/token <nil>
}

func ExampleOIDCProxyOptions() {
	idp := authtest.New()
	defer idp.Close()

	proxy, err := oauth.NewOIDCProxy(context.Background(), oauth.OIDCProxyOptions{
		ConfigURL: idp.ConfigurationURL(),
		// The provider issues opaque access tokens, so the proxy verifies
		// the ID token, whose audience is the client ID.
		VerifyIDToken:  true,
		RequiredScopes: []string{"openid"},
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:          "notes-server",
			UpstreamClientSecret:      "notes-server-secret",
			BaseURL:                   "http://localhost:8000",
			AllowedClientRedirectURIs: []string{"http://localhost:*"},
			ValidScopes:               []string{"openid", "email", "profile"},
			Store:                     store.NewMemory(),
			Consent:                   oauth.ConsentDisabled,
		},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	fmt.Println(proxy.ScopesSupported())
	// Output:
	// [openid]
	// [openid email profile]
}

func ExampleOIDCProxy() {
	idp := authtest.New()
	defer idp.Close()

	proxy, err := oauth.NewOIDCProxy(context.Background(), oauth.OIDCProxyOptions{
		ConfigURL: idp.ConfigurationURL(),
		Audience:  "http://localhost:8000/mcp",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:          "notes-server",
			UpstreamClientSecret:      "notes-server-secret",
			BaseURL:                   "http://localhost:8000",
			AllowedClientRedirectURIs: []string{"http://localhost:*"},
			Store:                     store.NewMemory(),
			Consent:                   oauth.ConsentDisabled,
		},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.Configuration.Issuer == idp.URL)
	fmt.Println(proxy.Configuration.SubjectTypesSupported)
	// Output:
	// true
	// [public]
}

func ExampleNewOIDCProxy() {
	idp := authtest.New()
	defer idp.Close()

	proxy, err := oauth.NewOIDCProxy(context.Background(), oauth.OIDCProxyOptions{
		ConfigURL: idp.ConfigurationURL(),
		Audience:  "http://localhost:8000/mcp",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:          "notes-server",
			UpstreamClientSecret:      "notes-server-secret",
			BaseURL:                   "http://localhost:8000",
			AllowedClientRedirectURIs: []string{"http://localhost:*"},
			Store:                     store.NewMemory(),
			Consent:                   oauth.ConsentDisabled,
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
	// /revoke
	// /.well-known/oauth-protected-resource/mcp
	// /auth/callback
}
