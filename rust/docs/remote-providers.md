---
title: Remote identity providers
description: Use a vendor's token verifier and protected resource metadata with a FastMCP server.
---

For a registered application with fixed credentials, see [OIDC proxies](#oidc-proxies).

Use `fastmcp-rs-auth-providers` when a remote authorization server issues
tokens directly to MCP clients. The library name is `fastmcp_auth_providers`.
Give the provider your server's public base URL, then pass it to
`FastMCP::auth`. The provider serves [protected resource metadata](auth.md#remote-authorization-servers)
and verifies each bearer token.

```rust
use fastmcp::FastMCP;
use fastmcp_auth_providers::RemoteProvider;

fn main() -> Result<(), fastmcp_auth_providers::ConfigError> {
    let auth = RemoteProvider::keycloak("https://login.example.com/realms/notes")
        .base_url("https://notes.example.com")
        .audience("notes-api")
        .required_scopes(["openid", "notes:read"])
        .build()?;
    let server = FastMCP::new("Notes").auth(auth);
    drop(server);
    Ok(())
}
```

Choose a constructor on `RemoteProvider`. Supply trusted configuration URLs.
For providers that bind the audience to the resource, the expected URL
starts at `/mcp` under your base URL. Mounting the server updates the path.
Use `resource_base_url` when the resource uses a different public base.
Build one provider per mount.

| Constructor | Token checks and defaults |
| --- | --- |
| `auth0_mcp(&configuration)` | Fetch an `OidcConfiguration` with `fastmcp_oauth::OidcConfiguration::fetch`. Auth0's issuer keeps its trailing slash for JWTs. The audience must include the resource URL. The verifier adds `permissions` to `scope` or `scp` before checking required scopes. |
| `authkit(domain)` | WorkOS AuthKit signs with RS256. The audience must include the resource URL. |
| `authplane(issuer)` | ES256 by default. Use `algorithm(Algorithm::RS256)` for RS256. The audience defaults to the resource URL and `audience` overrides it. Tokens with a `cnf` claim require proof of possession and fail bearer verification. |
| `descope(host, project_id)` | The audience must name the project. Issuers may name the project, one tenant under it, or one agentic MCP server. Use `descope_config(url)` for a project or agentic discovery URL. |
| `keycloak(realm_url)` | Set `audience` to restrict tokens to this service. By default the verifier requires `openid`. Explicit required scopes replace this default. |
| `propelauth(auth_url, client_id, client_secret)` | Introspects each token. Use `propelauth_with` and `IntrospectionOverrides` to set the timeout, cache TTL, capacity and exact resource string required in `aud`. Set the resource whenever services share an issuer. |
| `scalekit(environment_url, resource_id)` | Accepts both environment and resource issuers. The audience must name the resource ID. |
| `supabase(project_url)` | Uses `/auth/v1` and ES256 by default. Use `supabase_at` for a custom route and `algorithm` for RS256. The `authenticated` audience is shared across a project. Isolate services that must reject one another's tokens. |

Use `required_scopes` to enforce scopes on every request. Use
`scopes_supported` to advertise a different list. Authplane advertises nonempty
required scopes even with a custom verifier unless you explicitly set
`scopes_supported`, including an empty list. Descope discovers scopes
on the first metadata GET or HEAD when neither list is set and the verifier
has no supported scopes. It shares one fetch among callers, remembers
success, and waits five seconds before retrying failures. Responses without
discovered scopes carry `Cache-Control: no-store`.

A custom `verifier` replaces the vendor's token checks, including issuer,
audience, proof binding and permission extraction. It must validate tokens
for this resource. The HTTP layer still enforces explicit required scopes.

## OIDC proxies

Use `OidcProvider` when your server has a client ID and secret at Auth0,
AWS Cognito or Oracle Cloud Infrastructure. Register your server's
`/auth/callback` URL with the provider. Supply the application's client ID
and the server's public URL to `discover`, then configure the
[OAuth proxy](oauth-proxy.md). This example keeps state in memory for
one process. Use a persistent store when grants must survive restarts.

```rust,no_run
use fastmcp::{FastMCP, store::MemoryStore};
use fastmcp_auth_providers::OidcProvider;

#[tokio::main(flavor = "current_thread")]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let proxy = OidcProvider::auth0(
        "https://tenant.us.auth0.com/.well-known/openid-configuration",
        "https://notes.example.com",
    )?
    .required_scopes(["openid", "notes:read"])
    .discover("notes-client", "https://mcp.example.com")
    .await?
    .upstream_client_secret(std::env::var("AUTH0_CLIENT_SECRET")?)
    .store(MemoryStore::new())
    .build()?;
    FastMCP::new("Notes").auth(proxy).run().await?;
    Ok(())
}
```

All three profiles require `openid` by default. Set `required_scopes`
to replace it. A custom `verifier` takes responsibility for all token
checks, including scopes and the expected client.

| Constructor | How the profile checks access tokens |
| --- | --- |
| `auth0(config_url, audience)` | The API audience is required. The proxy sends it to the authorization and token endpoints and checks it on access tokens. |
| `aws_cognito(pool, Some("us-east-1"))` | The default region with `None` is `eu-central-1`. Use `aws_cognito_at(config_url)` for an explicit discovery URL. Cognito tokens must name the application in `client_id`. The verifier keeps only `sub`, `username` and `cognito:groups` as claims. |
| `oci(config_url, audience)` | Pass `Some("notes")` to require that audience, or `None` to skip the audience check. Oracle-hosted domains under `identity.oraclecloud.com` share an issuer. Discovery accepts that difference over HTTPS, and verification still checks the issuer and the domain's signing keys. |

For a custom Oracle domain whose issuer differs from the discovery host,
set `discovery(DiscoveryOptions::new().skip_issuer_check(true))` only
after confirming both addresses. The proxy omits scope from the upstream
code exchange. An OCI IAM access token needs a separate exchange before
a tool can use it for the OCI control plane.
