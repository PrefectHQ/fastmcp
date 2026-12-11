package providers_test

import (
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewKeycloak() {
	provider, err := providers.NewKeycloak(providers.KeycloakOptions{
		RealmURL: "https://keycloak.example.com/realms/myrealm",
		BaseURL:  "https://mcp.example.com",
		Audience: []string{"https://mcp.example.com/mcp"},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	fmt.Println(provider.RequiredScopes())
	fmt.Println(provider.Routes("/mcp")[0].Path)
	// Output:
	// [openid]
	// /.well-known/oauth-protected-resource/mcp
}

func ExampleKeycloakOptions() {
	provider, err := providers.NewKeycloak(providers.KeycloakOptions{
		RealmURL:       "https://keycloak.example.com/realms/myrealm/",
		BaseURL:        "https://mcp.example.com",
		RequiredScopes: []string{"openid", "notes:read"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.RequiredScopes())
	// Output: [openid notes:read]
}
