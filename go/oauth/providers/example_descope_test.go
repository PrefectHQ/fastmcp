package providers_test

import (
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewDescope() {
	provider, err := providers.NewDescope(providers.DescopeOptions{
		ConfigURL: "https://api.descope.com/v1/apps/P2abc123/.well-known/openid-configuration",
		BaseURL:   "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	fmt.Println(provider.ResourceURL("/mcp"))
	// Output: https://mcp.example.com/mcp
}

func ExampleDescopeOptions() {
	// The project ID and Descope's URL in place of a ConfigURL.
	provider, err := providers.NewDescope(providers.DescopeOptions{
		ProjectID:      "P2abc123",
		DescopeBaseURL: "https://api.descope.com",
		BaseURL:        "https://mcp.example.com",
		RequiredScopes: []string{"openid"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.RequiredScopes())
	// Output: [openid]
}

func ExampleDescope() {
	_, err := providers.NewDescope(providers.DescopeOptions{
		ConfigURL: "https://api.descope.com/v1/.well-known/openid-configuration",
		BaseURL:   "https://mcp.example.com",
	})
	fmt.Println(err)
	// Output: providers: could not extract the Descope project ID from the ConfigURL https://api.descope.com/v1
}

func ExampleDescope_Routes() {
	provider, err := providers.NewDescope(providers.DescopeOptions{
		ConfigURL: "https://api.descope.com/v1/apps/agentic/P2abc123/M123/.well-known/openid-configuration",
		BaseURL:   "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	// Building the routes makes no request: the scopes are discovered when
	// a client first asks for the metadata.
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-protected-resource/mcp
	// /.well-known/oauth-authorization-server
}
