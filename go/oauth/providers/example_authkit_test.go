package providers_test

import (
	"context"
	"fmt"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewAuthKit() {
	provider, err := providers.NewAuthKit(providers.AuthKitOptions{
		Domain:  "https://your-app.authkit.app",
		BaseURL: "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	// Tokens must name the resource URL, which the WorkOS dashboard lists
	// as a resource indicator.
	fmt.Println(provider.ResourceURL("/mcp"))
	// Output: https://mcp.example.com/mcp
}

func ExampleAuthKitOptions() {
	provider, err := providers.NewAuthKit(providers.AuthKitOptions{
		Domain:  "https://your-app.authkit.app",
		BaseURL: "https://mcp.example.com",
		// The MCP endpoint is public under another URL than the server's
		// own routes.
		ResourceBaseURL: "https://api.example.com",
		RequiredScopes:  []string{"openid"},
		ScopesSupported: []string{"openid", "profile", "email"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.ResourceURL("/mcp"))
	fmt.Println(provider.ScopesSupported())
	// Output:
	// https://api.example.com/mcp
	// [openid profile email]
}

func ExampleAudienceBoundProvider() {
	// A stand-in for an Auth0 tenant.
	tenant := authtest.New()
	defer tenant.Close()

	provider, err := providers.NewAuth0MCP(context.Background(), providers.Auth0MCPOptions{
		ConfigURL: tenant.ConfigurationURL(),
		BaseURL:   "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	provider.Routes("/mcp") // The server calls Routes before it serves.

	exp := time.Now().Add(time.Hour).Unix()
	for _, aud := range []string{"https://mcp.example.com/mcp", "https://other.example.com/mcp"} {
		token := tenant.Token(map[string]any{"iss": tenant.URL, "sub": "auth0|alice", "aud": aud, "exp": exp})
		_, err := provider.VerifyToken(context.Background(), token)
		fmt.Println(aud, err == nil)
	}
	// Output:
	// https://mcp.example.com/mcp true
	// https://other.example.com/mcp false
}

func ExampleAudienceBoundProvider_Routes() {
	provider, err := providers.NewAuthplane(providers.AuthplaneOptions{
		Issuer:  "https://auth.example.com",
		BaseURL: "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	// Routes binds the default verifier to the resource URL it advertises.
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output: /.well-known/oauth-protected-resource/mcp
}
