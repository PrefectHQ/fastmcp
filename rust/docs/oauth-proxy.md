---
title: OAuth proxy
description: Let MCP clients sign in through an identity provider without dynamic client registration, such as GitHub or Google, with the proxy as their authorization server.
---

An MCP client registers itself with the server it connects to, but
providers such as GitHub and Google register an app only by hand. An
`OAuthProxy` stands between the two: it is the
[authorization server](authorization-server.md) the MCP client sees, with
open registration, and it signs the user in at the upstream provider with
one OAuth app of its own. It is the port of Python FastMCP's `OAuthProxy`,
and a Rust proxy and a Python proxy with the same options can share a
store.

```rust no_run
use fastmcp::{FastMCP, transport::HttpConfig};
use fastmcp_auth::JwtVerifier;
use fastmcp_oauth::{Consent, OAuthProxy, keys::{KeySource, ServerKeys}};
use fastmcp_store_encrypted::EncryptedStore;
use fastmcp_store_file::FileStore;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let verifier = JwtVerifier::builder()
        .jwks_uri("https://idp.example.com/.well-known/jwks.json")
        .issuer("https://idp.example.com")
        .audience("https://api.example.com")
        .build()?;
    let keys = ServerKeys::derive(KeySource::UpstreamClientSecret("upstream-client-secret"))?;
    let dir = std::path::Path::new("/var/lib/notes/oauth").join(keys.storage_dir());
    let store = EncryptedStore::new(FileStore::new(dir)?, keys.storage_key())?;
    let auth = OAuthProxy::builder(
        "https://idp.example.com/authorize",
        "https://idp.example.com/oauth/token",
        "upstream-client-id",
        verifier,
        "https://mcp.example.com",
    )
    .upstream_client_secret("upstream-client-secret")
    .allowed_client_redirect_uris(["http://localhost:*", "http://127.0.0.1:*"])
    .consent(Consent::External)
    .store(store)
    .build()?;
    FastMCP::new("notes").auth(auth).run_http(HttpConfig::default()).await?;
    Ok(())
}
```

The upstream provider's OAuth app registers the proxy's callback,
`https://mcp.example.com/auth/callback`; `redirect_path` changes the path.

## How a sign-in goes

1. The MCP client registers at `/register` and gets a public client ID.
   The proxy issues no secrets, since it authenticates to the upstream
   provider itself.
2. The client's `/authorize` request starts a transaction, which the
   proxy keeps for 15 minutes, and the proxy sends the user to the
   upstream provider with its own client ID, its callback, and a PKCE
   challenge of its own.
3. The provider sends the user back to the callback. The proxy redeems
   the provider's code, keeps the provider's tokens under a code of its
   own for 5 minutes, and sends the user to the client's redirect URI
   with that code, the client's `state`, and the RFC 9207 `iss`.
4. The client redeems the code at `/token`, with its PKCE verifier, for
   the proxy's own HS256 JWTs: an access token, and a refresh token when
   the provider issued one. Their `aud` is the MCP endpoint's URL, and
   their `jti` names the provider's tokens in the store.
5. On each MCP request the proxy looks up the provider's access token,
   refreshes it when it has expired, and checks it with the upstream
   verifier. The handler sees the provider's token, with any claims the
   hooks extracted under `upstream_claims`.

Upstream tokens never reach the client.

## Options

`OAuthProxy::builder(authorization_endpoint, token_endpoint, client_id,
verifier, base_url)` takes the provider's endpoints, the proxy's client
ID there, a verifier of the provider's tokens, and the public URL the
proxy serves from. The builder's options are Python's arguments:

| Option | Python's argument |
| --- | --- |
| `upstream_client_secret` | `upstream_client_secret` |
| `upstream_revocation_endpoint` | `upstream_revocation_endpoint`; with one, the proxy serves `/revoke` |
| `upstream_auth_method` | `token_endpoint_auth_method` |
| `required_scopes`, `valid_scopes` | `required_scopes`, `valid_scopes` |
| `resource_base_url`, `issuer_url`, `service_documentation_url` | the same |
| `redirect_path` | `redirect_path` |
| `allowed_client_redirect_uris` | `allowed_client_redirect_uris` |
| `forward_pkce`, `forward_resource` | the same |
| `extra_authorize_param`, `extra_token_param` | `extra_authorize_params`, `extra_token_params` |
| `store` | `client_storage` |
| `jwt_signing_key`, `jwt_signing_key_bytes` | `jwt_signing_key` |
| `consent` | `require_authorization_consent` |
| `fallback_access_token_expiry`, `fallback_refresh_token_expiry` | the same |
| `access_token_expiry` | `access_token_expiry_seconds` |
| `token_expiry_threshold` | `token_expiry_threshold_seconds` |
| `client_registration_ttl` | `client_registration_ttl_seconds` |
| `cimd`, `cimd_enabled` | `cimd_manager`, `enable_cimd` |
| `hooks` | a subclass's overrides |
| `insecure_allow_any_client_redirect_uri` | none; see [Redirect URIs and consent](#redirect-uris-and-consent) |
| `http_client`, `clock` | none; the HTTP client for requests to the provider, and the time source for tests |

A proxy without a `jwt_signing_key` derives its signing key from the
upstream client secret, as Python's does; see [Keys](authorization-server.md#keys).

## The store

A proxy keeps clients, transactions, codes, the provider's tokens, and
the records of its own tokens in its store, in the collections and the
format Python FastMCP writes, so several replicas, or a Rust proxy and a
Python proxy, can share one. The provider's tokens are in it, so encrypt
it: Python's default store is a `FileStore` under the derived storage
directory, wrapped in an `EncryptedStore` with the derived storage key,
as the example above does. The [Storage](storage.md) page has the stores.

Two proxies for different MCP servers must not share a store. Each
proxy's codes and tokens name its issuer and MCP endpoint, and the other
refuses them, but registrations and the provider's tokens are kept under
the same keys.

Registration is open, and a registered client is kept forever by
default, as in Python, so anyone can grow the store by up to 64 KiB per
registration. Set `client_registration_ttl` to remove a client that has
not exchanged or refreshed a token for that long.

## Redirect URIs and consent

A client can register any redirect URI, so without a check anyone can
register a client that redirects to them, send a user signed in at the
provider a link to authorize it, and receive a code for that user.
Python FastMCP checks with a consent page. This version has no consent
page, so a proxy refuses to build with `Consent::Required`, the default,
or `Consent::Remember`. Use `Consent::External` when something in front
of the proxy asks the user which client they are approving, or
`Consent::Disabled` in development.

Without a consent page, the client redirect patterns are what stop that
attack, so a proxy refuses to build without
`allowed_client_redirect_uris` unless
`insecure_allow_any_client_redirect_uri(true)`. MCP clients that run on
the user's machine redirect to loopback, which `http://localhost:*` and
`http://127.0.0.1:*` allow. The patterns apply to every client:
registered ones, the upstream client ID used as a client ID, and clients
whose client ID is a [metadata document](authorization-server.md#client-id-metadata-documents),
whatever the document manager allows.

## OpenID Connect providers

`OidcProxyBuilder` configures a proxy from the provider's discovery
document, as Python's `OIDCProxy` does: the endpoints come from the
document, and the default verifier is a `JwtVerifier` for its issuer and
key set. `discover` fetches the document and returns the proxy's builder
for the rest of the options:

```rust no_run
use fastmcp_oauth::{Consent, OidcProxyBuilder};
use fastmcp::store::MemoryStore;

# async fn run() -> Result<(), fastmcp_oauth::ConfigError> {
let proxy = OidcProxyBuilder::new(
    "https://accounts.example.com/.well-known/openid-configuration",
    "upstream-client-id",
    "https://mcp.example.com",
)
.audience("https://api.example.com")
.discover()
.await?
.upstream_client_secret("upstream-client-secret")
.allowed_client_redirect_uris(["http://localhost:*"])
.consent(Consent::External)
.store(MemoryStore::new())
.build()?;
# Ok(())
# }
```

`audience` is sent to the provider's authorization and token endpoints,
and the default verifier checks it. `verify_id_token(true)` verifies the
provider's ID token in place of its access token, for a provider whose
access tokens are opaque; the required scopes are then checked against
the scopes the provider granted. `verifier` replaces the default
verifier.

The document must name the issuer it was fetched from: the URL less
`/.well-known/openid-configuration`, or the RFC 8414 form with
`/.well-known/oauth-authorization-server` inserted after the host. A
segment of the issuer in braces, as in Azure's multi-tenant
`https://login.microsoftonline.com/{tenantid}/v2.0`, stands for any one
segment, such as `common`. Without the check, the host of the document
could point the verifier at another issuer's tokens.

The default verifier checks that a token's `iss` equals the document's
issuer exactly, so for a templated issuer it refuses every real token,
whose `iss` names a tenant. Pass a `verifier` that accepts the tenants
you serve.
`DiscoveryOptions::skip_issuer_check(true)` turns it off for a provider
whose document breaks the rule, and `skip_strict_checks(true)` accepts a
document that lacks members the discovery spec requires. A document that
passed is kept for five minutes, for up to 128 URLs.

## Hooks

Python FastMCP's provider classes override `OAuthProxy` methods. A Rust
provider implements `ProxyHooks`, whose methods all have Python's
defaults, and passes it to `hooks`:

```rust
use fastmcp_oauth::{HookError, JsonObject, ProxyHooks};

struct Azure;

impl ProxyHooks for Azure {
    fn translate_scopes_from_idp(&self, scopes: Vec<String>) -> Vec<String> {
        let api = "api://notes/";
        scopes.into_iter().map(|s| s.trim_start_matches(api).to_owned()).collect()
    }

    async fn extract_upstream_claims(&self, tokens: &JsonObject) -> Result<Option<JsonObject>, HookError> {
        let mut claims = JsonObject::new();
        claims.insert("token_type".into(), tokens["token_type"].clone());
        Ok(Some(claims))
    }
}
```

The hooks shape the scopes sent with the code exchange and with a
refresh, the scopes read from a token response, the upstream
authorization URL, which token the verifier checks, the start of an
authorization, and the routes. A hook that fails or panics fails the
step it runs in: the authorization, the callback, the token exchange, or
the refresh. A refresh stores the provider's refreshed tokens before it
runs any hook, so a provider's rotated refresh token is never lost. A
`verification_token` hook that panics names no token, so the request is
refused. The `routes` and `set_mcp_path` hooks run when the routes are
built, where a panic stops the server from starting.

## Differences from Python FastMCP

These are deliberate, and each is stricter than Python:

- The consent page is not available, so `Consent::Required` and
  `Consent::Remember` are refused, and a proxy needs client redirect
  patterns unless `insecure_allow_any_client_redirect_uri(true)`. Python
  accepts any redirect URI without patterns.
- The client redirect patterns apply to document clients whatever the
  document manager allows. Python applies the manager's own patterns.
- An error from the provider at the callback ends the transaction, so
  its `state` cannot send a browser to the client again, and both the
  error and the code are sent only to a redirect URI the client may still
  use. Python keeps the transaction, and checks only the patterns.
- A code names the proxy's issuer and MCP endpoint, and another proxy on
  the same store refuses it. The records carry two members Python does
  not write, `issuer` and `resource`, which Python ignores.
- A grant's refreshes, the client's and the proxy's own, are made one at a
  time in a process, so two of them never present one upstream refresh
  token. Python locks only its own refreshes.
- When a refresh under a request fails, the token is refused if its grant
  has ended or cannot be read, even if the old upstream token still
  verifies. Python serves the old token.
- A lifetime from the provider is held between 0 and 10 years, so a
  negative or huge `refresh_expires_in` cannot make a record
  that never expires or one the store refuses. Python stores what it is
  given.
- `OidcProxyBuilder` checks the document's issuer, and ignores a `strict`
  member in the document. Python does neither.
- Requests to the provider follow no redirects and read at most 1 MiB;
  token requests time out after 30 seconds, and discovery after 10. A
  4xx answer without an `error` member
  fails at once; Python fails later.
- The callback's error pages show fixed messages, never the provider's
  text.
- A client's `state` has at most 4096 bytes, and a longer one gets
  `invalid_request`, since the proxy keeps it for 15 minutes for anyone
  who asks. Python stores any size.
- Of two callbacks for one transaction, only the first to end it issues
  a code. Python can issue two.
- A hook that panics fails its step and keeps a rotated upstream refresh
  token. Python's provider methods raise into the request.
- A store is required. Python makes an encrypted file store when given
  none.
