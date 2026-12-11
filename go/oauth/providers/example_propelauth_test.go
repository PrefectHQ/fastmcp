package providers_test

import (
	"fmt"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewPropelAuth() {
	provider, err := providers.NewPropelAuth(providers.PropelAuthOptions{
		AuthURL:                   "https://auth.example.com",
		IntrospectionClientID:     "notes-server",
		IntrospectionClientSecret: "notes-server-secret",
		BaseURL:                   "https://mcp.example.com",
		RequiredScopes:            []string{"read:user_data"},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	fmt.Println(provider.RequiredScopes())
	// Output: [read:user_data]
}

func ExamplePropelAuthOptions() {
	provider, err := providers.NewPropelAuth(providers.PropelAuthOptions{
		AuthURL:                   "https://auth.example.com",
		IntrospectionClientID:     "notes-server",
		IntrospectionClientSecret: "notes-server-secret",
		BaseURL:                   "https://mcp.example.com",
		// Several MCP servers share the PropelAuth project, so a token
		// must name this one.
		Resource: "https://mcp.example.com/mcp",
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.ResourceURL("/mcp"))
	// Output: https://mcp.example.com/mcp
}

func ExamplePropelAuthTokenIntrospectionOverrides() {
	provider, err := providers.NewPropelAuth(providers.PropelAuthOptions{
		AuthURL:                   "https://auth.example.com",
		IntrospectionClientID:     "notes-server",
		IntrospectionClientSecret: "notes-server-secret",
		BaseURL:                   "https://mcp.example.com",
		TokenIntrospectionOverrides: providers.PropelAuthTokenIntrospectionOverrides{
			Timeout:  5 * time.Second,
			CacheTTL: time.Minute,
		},
	})
	fmt.Println(provider != nil, err)
	// Output: true <nil>
}
