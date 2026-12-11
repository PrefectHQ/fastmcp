package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func ExampleNewAzure() {
	azure, err := providers.NewAzure(providers.AzureOptions{
		TenantID:       "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes: []string{"read", "write"},
		// Microsoft Graph scopes, for calls on the user's behalf.
		AdditionalAuthorizeScopes: []string{"User.Read"},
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
	server := fastmcp.New("notes", fastmcp.WithAuth(azure))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(azure.RequiredScopes())
	// Output: [read write]
}

func ExampleAzureOptions() {
	// An app that signs in users of several organizations names the
	// tenants it accepts.
	azure, err := providers.NewAzure(providers.AzureOptions{
		TenantID:       "organizations",
		AllowedTenants: []string{"72f988bf-86f1-41af-91ab-2d7cd011db47", "11111111-2222-3333-4444-555555555555"},
		RequiredScopes: []string{"read"},
		BaseAuthority:  "login.microsoftonline.com",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:     "notes-server",
			UpstreamClientSecret: "notes-server-secret",
			BaseURL:              "http://localhost:8000",
			Store:                store.NewMemory(),
		},
	})
	fmt.Println(azure != nil, err)

	_, err = providers.NewAzure(providers.AzureOptions{
		TenantID:       "common",
		RequiredScopes: []string{"read"},
		Proxy:          oauth.ProxyOptions{UpstreamClientID: "notes-server"},
	})
	fmt.Println(err != nil)
	// Output:
	// true <nil>
	// true
}

func ExampleAzure() {
	azure, err := providers.NewAzure(providers.AzureOptions{
		TenantID:                  "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes:            []string{"read"},
		AdditionalAuthorizeScopes: []string{"https://graph.microsoft.com/Mail.Read"},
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
	server := fastmcp.New("mail", fastmcp.WithAuth(azure))
	fastmcp.AddTool(server, "graph_token_length", func(ctx context.Context, _ struct{}) (int, error) {
		// The user's Entra ID token, exchanged for a Graph token.
		token, err := azure.OBOToken(ctx, "https://graph.microsoft.com/Mail.Read")
		return len(token), err
	})
	fmt.Println(azure.ScopesSupported())
	// Output: [read]
}

func ExampleAzure_OBOToken() {
	azure, err := providers.NewAzure(providers.AzureOptions{
		TenantID:       "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes: []string{"read"},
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
	// Outside a request there is no user token to exchange.
	_, err = azure.OBOToken(context.Background(), "https://graph.microsoft.com/User.Read")
	fmt.Println(err)
	// Output: providers: no access token in the context to exchange on behalf of the user
}

func ExampleAzure_ExchangeOBO() {
	// A stand-in for the tenant's token endpoint.
	entra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"access_token": "graph-token", "expires_in": 3599, "scope": %q}`, r.PostFormValue("scope")) //nolint:gosec // G705: a JSON stand-in for Entra ID
	}))
	defer entra.Close()

	azure, err := providers.NewAzure(providers.AzureOptions{
		TenantID:       "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes: []string{"read"},
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:      "notes-server",
			UpstreamClientSecret:  "notes-server-secret",
			UpstreamTokenEndpoint: entra.URL,
			BaseURL:               "http://localhost:8000",
			Store:                 store.NewMemory(),
		},
	})
	if err != nil {
		panic(err)
	}
	token, err := azure.ExchangeOBO(context.Background(), "users-entra-token", "https://graph.microsoft.com/User.Read")
	fmt.Println(token, err)
	// Output: graph-token <nil>
}

func ExampleNewAzureB2C() {
	// B2C tokens name the tenant's ID in iss.
	issuer := "https://mytenant.b2clogin.com/72f988bf-86f1-41af-91ab-2d7cd011db47/v2.0/"
	azure, err := providers.NewAzureB2C(providers.AzureB2COptions{
		TenantName: "mytenant",
		PolicyName: "B2C_1_susi",
		Azure: providers.AzureOptions{
			RequiredScopes: []string{"mcp-access"},
			TokenIssuer:    issuer,
			Proxy: oauth.ProxyOptions{
				UpstreamClientID:     "notes-server",
				UpstreamClientSecret: "notes-server-secret",
				BaseURL:              "http://localhost:8000",
				Store:                store.NewMemory(),
			},
		},
	})
	if err != nil {
		panic(err)
	}
	_, err = azure.ExchangeOBO(context.Background(), "users-token", "https://graph.microsoft.com/User.Read")
	fmt.Println(err)
	// Output: providers: Azure AD B2C does not support the on-behalf-of flow
}

func ExampleAzureB2COptions() {
	issuer := "https://auth.example.com/72f988bf-86f1-41af-91ab-2d7cd011db47/v2.0/"
	azure, err := providers.NewAzureB2C(providers.AzureB2COptions{
		TenantName:   "mytenant",
		PolicyName:   "B2C_1_susi",
		CustomDomain: "auth.example.com",
		Azure: providers.AzureOptions{
			RequiredScopes: []string{"mcp-access"},
			TokenIssuer:    issuer,
			Proxy: oauth.ProxyOptions{
				UpstreamClientID:     "notes-server",
				UpstreamClientSecret: "notes-server-secret",
				BaseURL:              "http://localhost:8000",
				Store:                store.NewMemory(),
			},
		},
	})
	fmt.Println(azure != nil, err)
	// Output: true <nil>
}

func ExampleNewAzureJWTVerifier() {
	verifier, err := providers.NewAzureJWTVerifier(providers.AzureVerifierOptions{
		ClientID:       "notes-server",
		TenantID:       "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes: []string{"access_as_user"},
	})
	if err != nil {
		panic(err)
	}
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        verifier,
		AuthorizationServers: []string{"https://login.microsoftonline.com/72f988bf-86f1-41af-91ab-2d7cd011db47/v2.0"},
		BaseURL:              "https://mcp.example.com",
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the metadata.
	fmt.Println(provider.ScopesSupported())
	// Output: [api://notes-server/access_as_user]
}

func ExampleAzureVerifierOptions() {
	verifier, err := providers.NewAzureJWTVerifier(providers.AzureVerifierOptions{
		ClientID:       "notes-server",
		TenantID:       "organizations",
		AllowedTenants: []string{"72f988bf-86f1-41af-91ab-2d7cd011db47"},
		IdentifierURI:  "api://notes",
		RequiredScopes: []string{"read"},
		BaseAuthority:  "login.microsoftonline.us",
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(verifier.RequiredScopes())
	// Output: [read]
}

func ExampleAzureJWTVerifier() {
	verifier, err := providers.NewAzureJWTVerifier(providers.AzureVerifierOptions{
		ClientID:       "notes-server",
		TenantID:       "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes: []string{"read"},
	})
	if err != nil {
		panic(err)
	}
	// Tokens carry the short form; clients ask Entra ID for the full one.
	fmt.Println(verifier.RequiredScopes(), verifier.ScopesSupported())
	// Output: [read] [api://notes-server/read]
}

func ExampleAzureJWTVerifier_ScopesSupported() {
	verifier, err := providers.NewAzureJWTVerifier(providers.AzureVerifierOptions{
		ClientID:       "notes-server",
		TenantID:       "72f988bf-86f1-41af-91ab-2d7cd011db47",
		RequiredScopes: []string{"openid", "read", "https://graph.microsoft.com/User.Read"},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(verifier.ScopesSupported())
	// Output: [openid api://notes-server/read https://graph.microsoft.com/User.Read]
}

func ExampleAzureJWTVerifier_ChallengeScopes() {
	verifier, err := providers.NewAzureJWTVerifier(providers.AzureVerifierOptions{
		ClientID: "notes-server",
		TenantID: "72f988bf-86f1-41af-91ab-2d7cd011db47",
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(verifier.ChallengeScopes([]string{"notes:delete"}))
	// Output: [api://notes-server/notes:delete]
}
