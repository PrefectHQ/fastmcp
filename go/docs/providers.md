---
title: Identity providers
description: Protect a server with GitHub, Google, Azure, Auth0, Keycloak, and other identity providers, configured with their endpoints, scopes, and token rules.
---

The `oauth/providers` package configures authentication for named
identity providers, Python FastMCP's `fastmcp.server.auth.providers`. It is
part of the `oauth` module:

```sh
go get github.com/prefectlabs/fastmcp-go/oauth
```

Each constructor returns one of three kinds of provider, and passes it to
`fastmcp.WithAuth`:

- An `auth.RemoteAuthProvider`, for a provider that registers MCP clients
  itself, such as Keycloak, Supabase, or WorkOS AuthKit. The server
  verifies the provider's tokens and names the provider in its protected
  resource metadata; [Authorization](auth.md) covers it.
- An `oauth.Proxy`, for a provider that does not register clients, such as
  GitHub or Google. The server is its clients' authorization server and
  holds one OAuth app at the provider; [Authorization server](oauth.md#a-proxy-in-front-of-another-identity-provider)
  covers it.
- An `oauth.OIDCProxy`, the same for an OpenID Connect provider, configured
  from its discovery document, such as Auth0 or AWS Cognito.

A proxy's options carry an `oauth.ProxyOptions` in `Proxy`. The constructor
fills in the provider's endpoints, token verifier, scopes, and hooks, each
only where you left it empty, and leaves the rest to you: `Store` is
required, the consent page is on by default, and without it
`AllowedClientRedirectURIs` is required, as for any proxy.

Each constructor's defaults are Python's: the same endpoints, required
scopes, extra parameters, and claims.

## Proxies

### GitHub

`providers.NewGitHub` is Python's `GitHubProvider`. Register an OAuth app
at GitHub with the callback `<BaseURL>/auth/callback`, and give its client
ID and secret. GitHub's tokens are opaque, so its `GitHubTokenVerifier`
calls GitHub's API on each request: `/user` for the user, whose numeric ID
is the subject, and `/user/repos` for the token's scopes. The required
scope is `user` by default. Set `Verifier.CacheTTL` to keep verifications
for a while, and `Verifier.APIURL` for GitHub Enterprise Server.

```go
func ExampleNewGitHub() {
	proxy, err := providers.NewGitHub(providers.GitHubOptions{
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
	// Output: [user]
}
```

A GitHub token names no audience, so the verifier cannot tell which OAuth
app a token is for, and any valid GitHub token passes, a personal access
token included. Inside the proxy that is safe, since the proxy checks only
tokens it got through its own app. When GitHub's API fails or rate-limits,
the verifier returns an error that is not `fastmcp.ErrInvalidToken`, so the
client gets 500 and keeps its token.

### Google

`providers.NewGoogle` returns an `oauth.Proxy` in front of Google, Python FastMCP's `GoogleProvider`. Create an OAuth client in the Google Cloud console with the redirect URI `<BaseURL>/auth/callback`. The proxy requires the `openid` scope by default, sends `access_type=offline` and `prompt=consent` so that Google issues a refresh token, and verifies tokens with Google's tokeninfo endpoint, refusing any token Google issued to another OAuth client. The short scope names `email` and `profile` stand for their full `https://www.googleapis.com/auth/userinfo.*` URIs.

```go
proxy, err := providers.NewGoogle(providers.GoogleOptions{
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
```

### Discord

`providers.NewDiscord` returns an `oauth.Proxy` in front of Discord, Python FastMCP's `DiscordProvider`. Register `<BaseURL>/auth/callback` as a redirect of your Discord application. The proxy requires the `identify` scope by default and verifies tokens with Discord's `/oauth2/@me` endpoint, refusing any token Discord issued to another application.

```go
proxy, err := providers.NewDiscord(providers.DiscordOptions{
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
// Output: [identify]
```

### Azure (Microsoft Entra ID)

`providers.NewAzure` puts an `oauth.Proxy` in front of an Entra ID tenant, Python FastMCP's `AzureProvider`. Register a web app with the redirect URI `<BaseURL>/auth/callback`, expose an API with your scopes (the Application ID URI defaults to `api://<client ID>`), and set `"requestedAccessTokenVersion": 2` in the manifest. `RequiredScopes` are the API's scopes in short form, such as `read`: the proxy asks Entra ID for `api://<client ID>/read`, always adds `offline_access`, sends `prompt=select_account` unless `Proxy.ExtraAuthorizeParams` is set, and gives clients back the short form. `AdditionalAuthorizeScopes` asks for other APIs' scopes, such as Microsoft Graph's, without advertising them. A multi-tenant `TenantID` (`organizations`, `consumers`, or `common`) needs `AllowedTenants` or `TokenIssuer`: Python accepts a token from any tenant there, and the Go port refuses to.

```go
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
```

A tool calls another API as the user with `azure.OBOToken(ctx, scopes...)`, Python's `EntraOBOToken`: one on-behalf-of (`jwt-bearer`) request to the tenant's token endpoint, with the token kept for that user and those scopes until five minutes before it expires. The scopes must be among `AdditionalAuthorizeScopes`, with admin consent granted.

```go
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
```

`providers.NewAzureB2C` configures the proxy for an Azure AD B2C user flow (Python's `AzureProvider.from_b2c`); it needs `TokenIssuer`, sends no `prompt`, and has no on-behalf-of flow. For a server that only verifies Entra ID tokens, `providers.NewAzureJWTVerifier` checks the tenant's keys, issuer, and the app's audiences, and advertises the scopes in full form; give it to `auth.NewRemoteAuthProvider`.

### WorkOS

`providers.NewWorkOS` is an `oauth.Proxy` in front of a WorkOS Connect application, Python FastMCP's `WorkOSProvider`; for AuthKit with dynamic client registration, use `providers.NewAuthKit`. Register `BaseURL` plus `/auth/callback` as the application's redirect URI. WorkOS access tokens are opaque, so a `providers.WorkOSTokenVerifier` checks each one at the AuthKit domain's `/oauth2/userinfo`, and the proxy checks `RequiredScopes` (none by default) against the scopes in WorkOS's token response, since the userinfo response lists none. WorkOS issues refresh tokens only for `offline_access`, which `ExtraAuthorizeParams` can ask for.

```go
proxy, err := providers.NewWorkOS(providers.WorkOSOptions{
	AuthKitDomain: "https://your-app.authkit.app",
	Proxy: oauth.ProxyOptions{
		UpstreamClientID:     "notes-server",
		UpstreamClientSecret: "notes-server-secret",
		BaseURL:              "http://localhost:8000",
		Store:                store.NewMemory(),
		// WorkOS issues a refresh token only for offline_access.
		ExtraAuthorizeParams: map[string]string{"scope": "openid profile email offline_access"},
	},
	RequiredScopes: []string{"openid", "profile", "email"},
})
```

### Clerk

`providers.NewClerk` is an `oauth.Proxy` in front of a Clerk instance, Python FastMCP's `ClerkProvider`. Give it the instance domain, such as `saving-primate-16.clerk.accounts.dev` (a scheme and trailing slash are dropped), and the OAuth application's client ID and secret; the secret may be empty for a public PKCE application, with a JWT signing key in its place. A `providers.ClerkTokenVerifier` checks each token at the instance's introspection endpoint, which must report it active, issued to the client ID, and with the required scopes (by default `openid`, `email`, and `profile`), and then reads the user's profile from `/oauth/userinfo`.

```go
proxy, err := providers.NewClerk(providers.ClerkOptions{
	Domain: "saving-primate-16.clerk.accounts.dev",
	Proxy: oauth.ProxyOptions{
		UpstreamClientID:     "notes-server",
		UpstreamClientSecret: "notes-server-secret",
		BaseURL:              "http://localhost:8000",
		Store:                store.NewMemory(),
	},
})
```

### Hugging Face

`providers.NewHuggingFace` is an `oauth.Proxy` in front of Hugging Face, Python FastMCP's `HuggingFaceProvider`. Register `BaseURL` plus `/auth/callback` as the OAuth app's redirect URI; a public PKCE app has no secret and needs a JWT signing key, and `ExtraAuthorizeParams` such as `{"orgIds": "your-org-id"}` asks for an organization grant. A `providers.HuggingFaceTokenVerifier` checks each opaque token at `https://huggingface.co/oauth/userinfo`, and the proxy checks `RequiredScopes`, by default `openid` and `profile`, against the scopes in Hugging Face's token response.

```go
proxy, err := providers.NewHuggingFace(providers.HuggingFaceOptions{
	Proxy: oauth.ProxyOptions{
		// A public PKCE app has no secret, so the proxy needs a key of
		// its own to sign its tokens.
		UpstreamClientID:   "notes-server",
		JWTSigningKeyBytes: []byte("2xoTorDFH12mTI5ip81htH7vx4LuwGHGDy7uSig-WvA="),
		BaseURL:            "http://localhost:8000",
		Store:              store.NewMemory(),
		// Asks the user to grant access to an organization.
		ExtraAuthorizeParams: map[string]string{"orgIds": "your-org-id"},
	},
	RequiredScopes: []string{"openid", "profile", "inference-api"},
})
```

## OpenID Connect proxies

### Auth0

`providers.NewAuth0` is Python's `Auth0Provider`, for an Auth0 application
with fixed credentials. It reads the tenant's discovery document from
`ConfigURL`, sends `Audience`, the identifier of the Auth0 API, to the
authorization and token endpoints, and verifies Auth0's JWTs for that
audience. The required scope is `openid` by default.

```go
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
```

### AWS Cognito

`providers.NewAWSCognito` fetches a Cognito user pool's discovery document, at `https://cognito-idp.<Region>.amazonaws.com/<UserPoolID>/.well-known/openid-configuration`, and returns an `oauth.OIDCProxy` in front of it. Create an app client with a secret, and add the proxy's callback, `BaseURL` followed by `/auth/callback`, as an allowed callback URL. The region defaults to `eu-central-1` and the required scopes to `openid`, as in Python. Cognito access tokens name their app client in `client_id` in place of `aud`, so the default verifier, an `AWSCognitoTokenVerifier`, checks `client_id` against `UpstreamClientID` and keeps only the claims `sub`, `username`, and `cognito:groups`.

```go
// A stand-in for the user pool. Without ConfigURL, NewAWSCognito
// fetches https://cognito-idp.eu-central-1.amazonaws.com/eu-central-1_XXXXXXXXX/.well-known/openid-configuration.
pool := authtest.New()
defer pool.Close()

proxy, err := providers.NewAWSCognito(context.Background(), providers.AWSCognitoOptions{
	UserPoolID: "eu-central-1_XXXXXXXXX",
	Region:     "eu-central-1",
	ConfigURL:  pool.ConfigurationURL(),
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
```

### OCI IAM identity domains

`providers.NewOCI` fetches an OCI IAM identity domain's discovery document and returns an `oauth.OIDCProxy` in front of it. Register a confidential integrated application in the domain, with the proxy's callback as its redirect URL. The required scopes default to `openid`, and `Audience`, when set, is checked and sent to the domain. Every Oracle-hosted domain names the issuer `https://identity.oraclecloud.com/`, which is not where its document is served, so for a `ConfigURL` on a host under `identity.oraclecloud.com` the provider turns off only the discovery issuer check; the verifier still pins that issuer and the domain's own JWKS. For a domain served from a custom host, set `Discovery.SkipIssuerCheck` yourself. The domain's access tokens do not call OCI's control plane; exchange them for a user principal session token in the tool that needs one.

```go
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
```

## Resource servers

### Keycloak

`providers.NewKeycloak` is Python's `KeycloakAuthProvider`, for Keycloak
26.6.0 or later, which registers MCP clients with dynamic client
registration or client ID metadata documents. It verifies the realm's JWTs
against `<RealmURL>/protocol/openid-connect/certs` with the realm as
issuer, and requires the `openid` scope by default, which makes Keycloak
put `sub` in its access tokens. Set `Audience` in production.

```go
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
```

### Supabase

`providers.NewSupabase` returns an `auth.RemoteAuthProvider` for Supabase Auth, which registers MCP clients itself. It verifies the project's JWTs against `<ProjectURL>/auth/v1/.well-known/jwks.json` with issuer `<ProjectURL>/auth/v1` and audience `authenticated`, signed with ES256 unless `Algorithm` says RS256, and forwards Supabase's authorization server metadata. Supabase Auth does not support resource indicators, so a token for another server on the same project passes; the constructor logs a warning about it.

```go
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
```

### WorkOS AuthKit

`providers.NewAuthKit` returns an `AudienceBoundProvider` for WorkOS AuthKit with dynamic client registration turned on in the WorkOS dashboard. It verifies RS256 tokens from `<Domain>/oauth2/jwks` with issuer `Domain`, and accepts only tokens whose `aud` is the resource URL it advertises, so list that URL as a resource indicator in WorkOS. Until the server builds its routes, that is the URL of an endpoint at `/mcp`; inside `auth.MultiAuth` too, the server's routes bind it to the real path. It forwards AuthKit's authorization server metadata.

```go
provider, err := providers.NewAuthKit(providers.AuthKitOptions{
	Domain:  "https://your-app.authkit.app",
	BaseURL: "https://mcp.example.com",
})
if err != nil {
	panic(err)
}
server := fastmcp.New("notes", fastmcp.WithAuth(provider))
_ = server // server.Run serves the MCP endpoint and the metadata.
// Tokens must name the resource URL, which the WorkOS dashboard lists
// as a resource indicator.
fmt.Println(provider.ResourceURL("/mcp"))
// Output: https://mcp.example.com/mcp
```

### Auth0 Auth for MCP

`providers.NewAuth0MCP` fetches the tenant's discovery document and returns an `AudienceBoundProvider` for Auth0's Auth for MCP, where Auth0 registers the clients. Turn on the Resource Parameter Compatibility Profile and create an API whose identifier is the server's resource URL: the default `Auth0JWTVerifier` accepts only tokens for that audience, and counts the `permissions` claim as scopes. For an Auth0 application with fixed credentials, use `NewAuth0` instead.

```go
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
```

### Descope

`providers.NewDescope` returns a provider for a Descope project's inbound app with dynamic client registration. Give the project's discovery URL (recommended) or an MCP server's. It verifies RS256 tokens with the project ID as audience, and accepts every issuer of the project: the project's, an MCP server's, and a tenant's. With no scopes configured, the protected resource metadata advertises the discovery document's `scopes_supported`, fetched when a client first asks.

```go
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
```

### Scalekit

`providers.NewScalekit` returns an `auth.RemoteAuthProvider` for an MCP server registered in Scalekit. It verifies RS256 tokens from `<EnvironmentURL>/keys` whose audience is the `ResourceID`, with either the environment or `<EnvironmentURL>/resources/<ResourceID>` as issuer, and forwards that resource's authorization server metadata.

```go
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
```

### PropelAuth

`providers.NewPropelAuth` returns an `auth.RemoteAuthProvider` that verifies tokens with PropelAuth's introspection endpoint, `<AuthURL>/oauth/2.1/introspect`, using the introspection credentials from the PropelAuth dashboard. Set `Resource` when several MCP servers share a PropelAuth project, so only tokens whose `aud` is this server are accepted. `TokenIntrospectionOverrides` sets the timeout, cache, and HTTP client.

```go
provider, err := providers.NewPropelAuth(providers.PropelAuthOptions{
	AuthURL:                   "https://auth.example.com",
	IntrospectionClientID:     "notes-server",
	IntrospectionClientSecret: "notes-server-secret",
	BaseURL:                   "https://mcp.example.com",
	RequiredScopes:            []string{"read:user_data"},
})
if err != nil {
	panic(err)
}
server := fastmcp.New("notes", fastmcp.WithAuth(provider))
_ = server // server.Run serves the MCP endpoint and the metadata.
fmt.Println(provider.RequiredScopes())
// Output: [read:user_data]
```

### Authplane

`providers.NewAuthplane` returns an `AudienceBoundProvider` for a self-hosted Authplane server. It verifies ES256 tokens (or RS256) from `<Issuer>/.well-known/jwks.json`, binds the audience to the advertised resource URL unless `Audience` is set, requires no scopes by default, and refuses DPoP-bound tokens (those with a `cnf` claim), since it never sees the DPoP proof.

```go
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
```

## Where Go and Python differ

- When a provider's API cannot answer, with a transport error, a server
  error, a rate limit, or a body that is not JSON, the Google, Discord,
  WorkOS, Clerk, and Hugging Face verifiers return an error that is not
  `fastmcp.ErrInvalidToken`, as the GitHub verifier does in both. The
  client gets 500 and keeps its token. Python refuses the token, so the
  client throws it away and signs in again.
- Azure with a multi-tenant `TenantID` (`organizations`, `consumers`, or
  `common`) needs `AllowedTenants` or `TokenIssuer`, and B2C needs
  `TokenIssuer`. Python accepts tokens from any tenant there, and checks no
  issuer for B2C. A `TokenVerifier` or hooks you set in `Proxy` are kept,
  where Python always uses its own.
- OCI checks the discovery document's issuer against its URL except on
  Oracle's own hosts, under `identity.oraclecloud.com`, whose documents all
  name `https://identity.oraclecloud.com/`. Python checks no issuer. The
  verifier pins the issuer and the domain's own keys in both.
- The Clerk verifier counts a token as active only when the introspection
  response's `active` is the JSON boolean true, and refuses a `scope` or
  `aud` that is not a string.
- The Cognito verifier refuses a discovery document with no issuer.
- Options that Python does not have point a verifier at another API, for
  GitHub Enterprise Server or a test stand-in: `GitHubVerifierOptions.APIURL`,
  `GoogleVerifierOptions.TokenInfoURL` and `UserInfoURL`,
  `DiscordVerifierOptions.APIURL`, and `AWSCognitoOptions.ConfigURL`.
- AuthKit, Auth0 Auth for MCP, and Authplane check the audience from the
  start, against the resource URL of an endpoint at `/mcp` until the
  server builds its routes for the real path. Python checks no audience
  until its path is set.
- Descope's scope discovery waits 5 seconds after a failure before it
  fetches again, and requests during a fetch share it. Python fetches on
  every request while discovery fails.
- A proxy needs a `Store`, as every `oauth.Proxy` does. Python defaults to
  encrypted files under its data directory.
