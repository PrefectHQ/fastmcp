package providers_test

import (
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewAuthplane() {
	provider, err := providers.NewAuthplane(providers.AuthplaneOptions{
		Issuer:         "https://auth.example.com",
		BaseURL:        "https://mcp.example.com",
		RequiredScopes: []string{"tools/read"},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	fmt.Println(provider.RequiredScopes())
	// Output: [tools/read]
}

func ExampleAuthplaneOptions() {
	_, err := providers.NewAuthplane(providers.AuthplaneOptions{
		Issuer:    "https://auth.example.com",
		BaseURL:   "https://mcp.example.com",
		Algorithm: "HS256",
	})
	fmt.Println(err)
	// Output: providers: unsupported signing algorithm "HS256"; Authplane signs access tokens only with ES256 or RS256
}
