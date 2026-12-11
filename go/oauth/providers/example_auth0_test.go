package providers_test

import (
	"context"
	"fmt"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewAuth0() {
	// A stand-in for the tenant, at its discovery URL, such as
	// https://your-tenant.us.auth0.com/.well-known/openid-configuration.
	tenant := authtest.New()
	defer tenant.Close()

	proxy, err := providers.NewAuth0(context.Background(), providers.Auth0Options{
		ConfigURL: tenant.ConfigurationURL(),
		Audience:  "https://api.example.com",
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
	// Output: [openid]
}

func ExampleAuth0Options() {
	tenant := authtest.New()
	defer tenant.Close()

	proxy, err := providers.NewAuth0(context.Background(), providers.Auth0Options{
		ConfigURL:      tenant.ConfigurationURL(),
		Audience:       "https://api.example.com",
		RequiredScopes: []string{"openid", "read:notes"},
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
	// Output: [openid read:notes]
}
