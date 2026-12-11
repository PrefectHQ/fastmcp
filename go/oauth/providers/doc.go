// Package providers configures authentication for named identity
// providers, such as GitHub, Google, Azure, and Auth0, on top of packages
// auth and oauth. It is Python FastMCP's fastmcp.server.auth.providers.
//
// Each provider is one of three kinds:
//
//   - A resource server, an [auth.RemoteAuthProvider], for a provider that
//     registers MCP clients itself, such as Keycloak, Supabase, or
//     WorkOS AuthKit: the server verifies the provider's tokens and
//     advertises it in protected resource metadata.
//   - An [oauth.Proxy] for a provider that does not register clients, such
//     as GitHub or Google: the server is the clients' authorization
//     server, and holds one OAuth app at the provider.
//   - An [oauth.OIDCProxy], the same for an OpenID Connect provider,
//     configured from its discovery document, such as Auth0 or AWS
//     Cognito.
//
// Each constructor fills in the provider's endpoints, scopes, and token
// verifier, as Python does, and leaves every other option, the consent
// page and the redirect URI patterns among them, to the
// [oauth.ProxyOptions] it is given.
package providers
