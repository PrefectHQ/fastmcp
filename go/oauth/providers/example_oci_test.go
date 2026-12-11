package providers_test

import (
	"context"
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewOCI() {
	// A stand-in for the identity domain, at its discovery URL, such as
	// https://idcs-0123456789abcdef.identity.oraclecloud.com/.well-known/openid-configuration.
	domain := authtest.New()
	defer domain.Close()

	proxy, err := providers.NewOCI(context.Background(), providers.OCIOptions{
		ConfigURL: domain.ConfigurationURL(),
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid]
}

func ExampleOCIOptions() {
	domain := authtest.New()
	defer domain.Close()

	proxy, err := providers.NewOCI(context.Background(), providers.OCIOptions{
		ConfigURL:      domain.ConfigurationURL(),
		Audience:       "https://notes.example.com",
		RequiredScopes: []string{"openid", "profile", "email"},
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(proxy.RequiredScopes())
	// Output: [openid profile email]
}
