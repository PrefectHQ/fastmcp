package providers_test

import (
	"context"
	"fmt"
	"time"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

func ExampleNewAuth0MCP() {
	// A stand-in for the tenant, at its discovery URL, such as
	// https://your-tenant.us.auth0.com/.well-known/openid-configuration.
	tenant := authtest.New()
	defer tenant.Close()

	provider, err := providers.NewAuth0MCP(context.Background(), providers.Auth0MCPOptions{
		ConfigURL: tenant.ConfigurationURL(),
		BaseURL:   "http://localhost:8000",
	})
	if err != nil {
		panic(err)
	}
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// The Auth0 API's identifier is the resource URL.
	fmt.Println(provider.ResourceURL("/mcp"))
	// Output:
	// /.well-known/oauth-protected-resource/mcp
	// /.well-known/oauth-authorization-server
	// http://localhost:8000/mcp
}

func ExampleAuth0MCPOptions() {
	tenant := authtest.New()
	defer tenant.Close()

	provider, err := providers.NewAuth0MCP(context.Background(), providers.Auth0MCPOptions{
		ConfigURL: tenant.ConfigurationURL(),
		BaseURL:   "http://localhost:8000",
		// Permissions of the Auth0 API count as scopes.
		RequiredScopes:  []string{"read:notes"},
		ScopesSupported: []string{"read:notes", "write:notes"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(provider.RequiredScopes())
	fmt.Println(provider.ScopesSupported())
	// Output:
	// [read:notes]
	// [read:notes write:notes]
}

func ExampleNewAuth0JWTVerifier() {
	verifier, err := providers.NewAuth0JWTVerifier(auth.JWTOptions{
		JWKSURI:        "https://your-tenant.us.auth0.com/.well-known/jwks.json",
		Issuer:         []string{"https://your-tenant.us.auth0.com/"},
		Audience:       []string{"https://api.example.com"},
		RequiredScopes: []string{"read:notes"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(verifier.RequiredScopes())
	// Output: [read:notes]
}

func ExampleAuth0JWTVerifier() {
	tenant := authtest.New()
	defer tenant.Close()

	verifier, err := providers.NewAuth0JWTVerifier(auth.JWTOptions{
		JWKSURI:  tenant.JWKSURI(),
		Issuer:   []string{tenant.URL},
		Audience: []string{"https://api.example.com"},
	})
	if err != nil {
		panic(err)
	}
	token := tenant.Token(map[string]any{
		"iss":         tenant.URL,
		"sub":         "auth0|alice",
		"aud":         "https://api.example.com",
		"exp":         time.Now().Add(time.Hour).Unix(),
		"scope":       "openid",
		"permissions": []string{"read:notes"},
	})
	verified, err := verifier.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Scopes)
	// Output: [openid read:notes]
}

func ExampleAuth0JWTVerifier_VerifyToken() {
	tenant := authtest.New()
	defer tenant.Close()

	verifier, err := providers.NewAuth0JWTVerifier(auth.JWTOptions{
		JWKSURI:        tenant.JWKSURI(),
		Issuer:         []string{tenant.URL},
		Audience:       []string{"https://api.example.com"},
		RequiredScopes: []string{"write:notes"},
	})
	if err != nil {
		panic(err)
	}
	token := tenant.Token(map[string]any{
		"iss":         tenant.URL,
		"sub":         "auth0|alice",
		"aud":         "https://api.example.com",
		"exp":         time.Now().Add(time.Hour).Unix(),
		"permissions": "read:notes",
	})
	_, err = verifier.VerifyToken(context.Background(), token)
	fmt.Println(err)
	// Output: fastmcp: invalid token: the token lacks a required scope or permission
}
