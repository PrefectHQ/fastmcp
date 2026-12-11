package providers_test

import (
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewScalekit() {
	provider, err := providers.NewScalekit(providers.ScalekitOptions{
		EnvironmentURL: "https://your-env.scalekit.com",
		ResourceID:     "res_92015146095",
		BaseURL:        "https://mcp.example.com",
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

func ExampleScalekitOptions() {
	provider, err := providers.NewScalekit(providers.ScalekitOptions{
		EnvironmentURL:  "https://your-env.scalekit.com",
		ResourceID:      "res_92015146095",
		BaseURL:         "https://mcp.example.com",
		RequiredScopes:  []string{"todo:read"},
		ScopesSupported: []string{"todo:read", "todo:write"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.RequiredScopes())
	fmt.Println(provider.ScopesSupported())
	// Output:
	// [todo:read]
	// [todo:read todo:write]
}
