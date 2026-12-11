package providers_test

import (
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewSupabase() {
	provider, err := providers.NewSupabase(providers.SupabaseOptions{
		ProjectURL: "https://abc123.supabase.co",
		BaseURL:    "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-protected-resource/mcp
	// /.well-known/oauth-authorization-server
}

func ExampleSupabaseOptions() {
	provider, err := providers.NewSupabase(providers.SupabaseOptions{
		ProjectURL: "https://supabase.example.com",
		BaseURL:    "https://mcp.example.com",
		// A self-hosted Supabase Auth on its own route, signing with RS256.
		AuthRoute:      "/custom/auth",
		Algorithm:      "RS256",
		RequiredScopes: []string{"openid"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.RequiredScopes())
	// Output: [openid]
}
