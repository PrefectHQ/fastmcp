package main

import (
	"context"
	"fmt"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
	"github.com/prefectlabs/fastmcp-go/store"
)

func proxy(base string) oauth.ProxyOptions {
	return oauth.ProxyOptions{
		UpstreamClientID: "demo-app", UpstreamClientSecret: "local-example-only",
		BaseURL: base, Store: store.NewMemory(),
	}
}

func provider(ctx context.Context, name string) (fastmcp.AuthProvider, error) {
	switch name {
	case "auth0_mcp", "aws_oauth", "oci_oauth":
		// These constructors fetch discovery metadata immediately.
		idp := authtest.New()
		defer idp.Close()
		switch name {
		case "auth0_mcp":
			return providers.NewAuth0MCP(ctx, providers.Auth0MCPOptions{ConfigURL: idp.ConfigurationURL(), BaseURL: root})
		case "aws_oauth":
			return providers.NewAWSCognito(ctx, providers.AWSCognitoOptions{ConfigURL: idp.ConfigurationURL(), UserPoolID: "eu-central-1_XXXXXXXXX", Region: "eu-central-1", Proxy: proxy(root)})
		default:
			return providers.NewOCI(ctx, providers.OCIOptions{ConfigURL: idp.ConfigurationURL(), Proxy: proxy(root)})
		}
	case "authkit":
		return providers.NewAuthKit(providers.AuthKitOptions{Domain: "https://tenant.example.com", BaseURL: root})
	case "azure_oauth":
		return providers.NewAzure(providers.AzureOptions{TenantID: "11111111-2222-3333-4444-555555555555", RequiredScopes: []string{"read"}, Proxy: proxy(root)})
	case "clerk_oauth":
		return providers.NewClerk(providers.ClerkOptions{Domain: "tenant.example.com", Proxy: proxy(root)})
	case "discord_oauth":
		return providers.NewDiscord(providers.DiscordOptions{Proxy: proxy(root)})
	case "github_oauth":
		return providers.NewGitHub(providers.GitHubOptions{Proxy: proxy(root)})
	case "google_oauth":
		return providers.NewGoogle(providers.GoogleOptions{Proxy: proxy(root)})
	case "huggingface_oauth":
		return providers.NewHuggingFace(providers.HuggingFaceOptions{Proxy: proxy(root)})
	case "keycloak_oauth":
		return providers.NewKeycloak(providers.KeycloakOptions{RealmURL: "https://tenant.example.com/realms/demo", BaseURL: root, Audience: []string{root + "/mcp"}})
	case "propelauth_oauth":
		return providers.NewPropelAuth(providers.PropelAuthOptions{AuthURL: "https://tenant.example.com", BaseURL: root, IntrospectionClientID: "demo-app", IntrospectionClientSecret: "local-example-only"})
	case "scalekit_oauth":
		return providers.NewScalekit(providers.ScalekitOptions{EnvironmentURL: "https://tenant.example.com", ResourceID: "res_92015146095", BaseURL: root})
	case "workos_oauth":
		return providers.NewWorkOS(providers.WorkOSOptions{AuthKitDomain: "https://tenant.example.com", Proxy: proxy(root)})
	default:
		return nil, fmt.Errorf("unknown auth example %q (see README.md)", name)
	}
}
