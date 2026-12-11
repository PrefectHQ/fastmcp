---
title: Authorization server
description: Issue tokens from the MCP server itself, with the OAuth 2.1 endpoints the MCP authorization spec names, over storage you provide or in memory.
---

[Authentication](auth.md) covers a server that verifies tokens another
service issued. A server can also issue its own: it then is the OAuth 2.1
authorization server as well as the resource server, and serves the
endpoints an MCP client uses to get a token. The `fastmcp-rs-oauth` crate,
whose library is `fastmcp_oauth`, holds them. `AuthorizationServer` serves
the endpoints over an `OAuthProvider`, which stores clients, codes, and
tokens, and as the server's auth provider verifies the tokens it issued:

```rust no_run
use fastmcp::{FastMCP, transport::HttpConfig};
use fastmcp_oauth::{AuthorizationServer, ClientRegistrationOptions, InMemoryOAuthProvider};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let registration = ClientRegistrationOptions::new()
        .valid_scopes(["notes:read", "notes:write"])
        .default_scopes(["notes:read"]);
    let auth = AuthorizationServer::builder(InMemoryOAuthProvider::new(), "http://localhost:8000")
        .client_registration(registration)
        .revocation(true)
        .required_scopes(["notes:read"])
        .build()?;
    FastMCP::new("notes").auth(auth).run_http(HttpConfig::default()).await?;
    Ok(())
}
```

Add the crate next to `fastmcp-rs`:

```toml
[dependencies]
fastmcp-rs = { git = "https://github.com/prefectlabs/fastmcp-rs" }
fastmcp-rs-oauth = { git = "https://github.com/prefectlabs/fastmcp-rs" }
```

`AuthorizationServer` is the port of Python FastMCP's `OAuthProvider`, and
its endpoints are the ports of the MCP SDK's handlers. The tests replay
151 HTTP requests that Python FastMCP 4.2.8 answered over its
`InMemoryOAuthProvider`, and expect the same status, headers, and body,
except for the 8 answers that
[Differences from Python FastMCP](#differences-from-python-fastmcp)
changes.

## The endpoints

| Path | What it does |
| --- | --- |
| `/.well-known/oauth-authorization-server` | RFC 8414 metadata: the issuer and the other endpoints. |
| `/authorize` | The authorization code request, with PKCE S256 required. |
| `/token` | Codes and refresh tokens for tokens. |
| `/register` | RFC 7591 dynamic client registration, with `client_registration`. |
| `/revoke` | RFC 7009 revocation, with `revocation(true)`. |
| `/.well-known/oauth-protected-resource/<path>` | RFC 9728 metadata that names this server as the authorization server. |

The endpoint URLs in the metadata are below the base URL, which is where
the server is reached; the routes are served from the server's root. A
server mounted below a path, such as `https://example.com/api`, gets
`https://example.com/api/token` in the metadata and serves `/token` to
the application that mounts it.

`issuer_url` sets the issuer when it is not the base URL. RFC 8414 puts
the metadata of an issuer with a path at a path-aware URL:
`https://example.com/auth` is discovered at
`/.well-known/oauth-authorization-server/auth`. Those routes, with the
OpenID Connect alias `/.well-known/openid-configuration`, are the
provider's `well_known_routes`, for an application to serve at its root.

The issuer must be https, except on `localhost`, `127.0.0.1`, and `[::1]`,
and must have no query or fragment; `build` returns a `ConfigError`
otherwise.

Every endpoint answers as the MCP SDK does: errors in the OAuth form,
`{"error": ..., "error_description": ...}`, with the SDK's words, and
`Cache-Control: no-store` on every code and token response. Two answers
follow Python FastMCP rather than the SDK, as the MCP spec requires: a
client that fails to authenticate at `/token` gets `invalid_client`, and
an invalid or expired code or refresh token gets 401.

## What the endpoints check

The endpoints check every request before they call the provider:

- The authorization request names a registered client and a redirect URI
  the client registered, compared after normalizing both as Python does.
  An error goes back to that redirect URI; without a valid one, it is
  shown to the person in the browser instead.
- The client asks only for scopes it registered.
- PKCE: the request has an S256 `code_challenge`, and the token request
  has the `code_verifier` that hashes to it, compared in constant time.
- A code goes only to the client it was issued to, only before it
  expires, and only with the redirect URI of its request when the request
  named one.
- A refresh token goes only to its client, and asks for no scope it did
  not grant.
- Clients authenticate at `/token` and `/revoke` with the method they
  registered: `client_secret_post`, `client_secret_basic`, or `none`.
  Secrets are compared in constant time, and an expired secret is
  refused.  A provider may return a client with `client_secret_sha256`,
  the SHA-256 hash of the secret in lowercase hex, in place of
  `client_secret`, so that it need not keep the secret.  The field
  serializes as `fastmcp_client_secret_sha256`, so a provider that
  stores `ClientInfo` with serde keeps it, and the registration response
  leaves it out.
- Registration refuses a redirect URI the client's `application_type`
  may not use, under RFC 7591 and SEP-837: a `web` client must use https
  on a host that is not loopback, and a `native` client, the default, a
  custom scheme, https, or http on a loopback host. Neither may use
  `javascript:`, `data:`, `file:`, or `vbscript:`. Registration also
  refuses a body over 64 KiB.
- Every endpoint answers 413 to a body over 4 MiB, as the MCP SDK does,
  or over the server's `max_request_body_bytes` when that is lower. An
  application that mounts the routes itself sets the second limit with
  axum's `DefaultBodyLimit` layer; without one, axum's default of 2 MB
  applies.
- Every code is for this server's MCP endpoint as its RFC 8707
  `resource`: a request that names another resource gets
  `invalid_target`, and one that names none gets the endpoint. The server
  accepts an access token only when its resource is the endpoint,
  ignoring a trailing `/`, so servers that share a provider's store do
  not accept each other's tokens.

## Writing a provider

`OAuthProvider` is the MCP SDK's `OAuthAuthorizationServerProvider`. It
stores and issues; the endpoints have checked the request before they
call it. Implement it over your database:

```rust
use fastmcp::AccessToken;
use fastmcp_oauth::{
    AuthorizationCode, AuthorizationParams, ClientInfo, OAuthProvider, ProviderError,
    RefreshToken, RevocableToken, TokenResponse,
};

struct Database;

impl OAuthProvider for Database {
    async fn get_client(&self, client_id: &str) -> Result<Option<ClientInfo>, ProviderError> {
        // Read the client from your table.
        Ok(None)
    }

    async fn register_client(&self, client: ClientInfo) -> Result<(), ProviderError> {
        Ok(())
    }

    async fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        // Store the request and send the browser to your login page.
        Ok("https://login.example.com/".to_owned())
    }

    async fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> Result<Option<AuthorizationCode>, ProviderError> {
        Ok(None)
    }

    async fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> Result<TokenResponse, ProviderError> {
        // Delete the code with an operation that says whether it deleted
        // it, and issue tokens only if it did.
        Ok(TokenResponse::bearer("token"))
    }

    async fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> Result<Option<RefreshToken>, ProviderError> {
        Ok(None)
    }

    async fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> Result<TokenResponse, ProviderError> {
        Ok(TokenResponse::bearer("token"))
    }

    async fn load_access_token(&self, token: &str) -> Result<Option<AccessToken>, ProviderError> {
        Ok(None)
    }

    async fn revoke_token(&self, token: RevocableToken) -> Result<(), ProviderError> {
        Ok(())
    }
}
```

What the provider must do itself:

- Use a code once. Two token requests can present the same code at the
  same moment and both pass the endpoint's checks, so the exchange must
  remove the code with an operation that says whether it removed it, and
  refuse the loser with `invalid_grant`. A refresh token that rotates
  needs the same.
- Return `None` from `load_access_token` for an expired token: it is how
  every MCP request's bearer token is verified.
- Keep the `resource` of the code or refresh token on the tokens it
  issues, and return it from `load_access_token`. The endpoints set it to
  the server's MCP endpoint, and the server refuses a token without it.
- Issue codes and tokens with at least 128 bits of randomness.

Return `ProviderError::Authorize`, `ProviderError::Token`, or
`ProviderError::Registration` to send an OAuth error to the client. Any
other error, `ProviderError::Failed`, is logged and answered with 500, or
`server_error` at `/authorize`, without its text, which can name a store
or an upstream service.

`InMemoryOAuthProvider` keeps everything in memory and authorizes every
request at once, without a login: it is for tests and development. Codes
last five minutes, access tokens an hour, and a refresh token until it is
used. An expired access token is removed when it is presented; its refresh
token stays, so the client can refresh. A code exchanged a second time, or
a refresh token presented after it was rotated, by the client it was
issued to, revokes every token that came from the same code, as RFC 9700
recommends; the records of the spent code and tokens go with it, so a
second replay costs one lookup.

## Options of Python FastMCP's enhanced handler

Python FastMCP's OAuth proxy answers authorization requests with two
additions, which `AuthorizationServer` offers as options:

- `issuer_in_redirects`, on by default, adds the RFC 9207 `iss` parameter
  to every redirect back to a client that carries a `code` or an `error`,
  replacing any `iss` already there, and advertises
  `authorization_response_iss_parameter_supported`. A client that talks
  to several authorization servers checks it to tell which one answered.
- `unknown_client_help(true)` answers a request from a client ID the
  server does not know with a page that tells the person to reconnect,
  for a browser, and otherwise with JSON that points at `/register`. An
  MCP client that cached a registration the server has since forgotten
  then re-registers.

`identity_assertion(true)` accepts the SEP-990 identity assertion grant,
which `OAuthProvider::exchange_identity_assertion` handles, from
confidential clients registered for it. A public client does not
authenticate, so the assertion is its only credential and whoever holds a
stolen one can redeem it; `identity_assertion_public_clients(true)` lets
public clients use the grant anyway.

## Client ID metadata documents

An MCP client can skip registration and name an https URL as its client
ID: the URL serves a JSON document with the client's name, redirect URIs,
and keys, as draft-parecki-oauth-client-id-metadata-document describes.
`cimd(manager)` makes the server fetch and cache those documents, accept
`private_key_jwt` client authentication from clients whose documents
publish keys, and advertise both in the metadata:

```rust
use fastmcp_oauth::{AuthorizationServer, InMemoryOAuthProvider, cimd::CimdClientManager};

let manager = CimdClientManager::builder()
    .valid_scopes(["notes:read"])
    .allowed_redirect_uri_patterns(["http://localhost:*", "http://127.0.0.1:*"])
    .build();
let server = AuthorizationServer::builder(InMemoryOAuthProvider::new(), "https://mcp.example.com")
    .cimd(manager)
    .build()?;
# Ok::<(), fastmcp_oauth::ConfigError>(())
```

A document client may use only the redirect URIs its document lists, and
also match `allowed_redirect_uri_patterns` when the manager has them. Its
scope is narrowed to the manager's `valid_scopes`, or to the registration
options' `valid_scopes` when the manager has none, so a document cannot
claim a scope that registration would refuse. Without either, it is
narrowed to the server's `required_scopes`, and without those a document
client gets no scope, as in Python. It never gets the identity assertion
grant, which registration refuses too.

The documents are fetched through `fastmcp_auth::ssrf`, so a client ID
cannot point the server at an internal address. One fetch runs per URL
at a time, and a failed fetch is remembered for 30 seconds. A fetch can
take its whole 30-second timeout when the server answers slowly, so the
manager limits how many run at once, and a request past a limit resolves
no client:

- at most 128 in all, of which 32 are kept for refreshes of documents
  already in the cache, so new client IDs can hold at most 96;
- at most 4 against one registrable domain by the public suffix list
  (`example.com` for `a.example.com`, `example.co.uk` for
  `a.example.co.uk`), so 16 slow fetches need 16 domains;
- at most 32 against one resolved address, so many domains that point at
  one slow server share its 32. It is 8 times the per-domain limit
  because CDNs and static hosts put many unrelated sites on one address;
  at 4, one attacker domain with a slow origin locked out every new
  client behind that address.

These limits count document and key set fetches together.

When the refresh of a cached document is refused by these limits or
fails, the manager serves the stale document instead, for up to an hour
past its freshness (`max_staleness` on the builder changes that), unless
its response said `no-cache`. After a failed refresh it serves the stale
document for 30 seconds before it tries again. Python serves no stale
document. A document stays fresh for at most an hour, whatever its
response says; Python has no limit. One registrable domain may hold at
most a sixteenth of the cache, and a new document from a domain at its
share replaces one of that domain's. A full cache makes room for a new
document by dropping the documents it can no longer serve, then one
from the domain that holds the most. Within a domain a stale document or
a failure goes first, then the least recently used fresh document. So a
flood of documents from a few domains cannot push out other clients'
documents, and documents that claim to stay fresh for days cannot keep
new client IDs out of the cache. Python drops the oldest entry.

A document's `jwks_uri` key set is fetched through the same SSRF-safe
fetcher, at most 64 KiB, and cached by its URL alone for an hour, 100
sets at most, so neither the client nor the assertion's algorithm makes
a second copy. A key set fetch takes a place among the fetches above as
a new URL does, and it runs only while a request waits for it: requests
for the same URL share it, and when the last one hangs up the fetch
stops and frees its place. A fetch counts as tried when it starts, so
one that every request hung up on still holds off the next fetch of
that URL for 30 seconds. Python fetches a key set for each verifier it
builds and has no limits.

Each `private_key_jwt` assertion is accepted once: the manager records its
`jti` in a store until the assertion expires, at most 1,000 per client,
so one client cannot fill the record for the others. `store` shares the
record between replicas. `fastmcp::store::Store` has no insert-if-absent
operation, so two replicas that check the same new
assertion at the same moment can both accept it; a replay that arrives
later is refused.

## Keys

A server that signs its own tokens derives its keys as Python FastMCP's
OAuth proxy does, so the two read each other's tokens and storage from
the same settings. `fastmcp_oauth::keys::ServerKeys::derive` takes the
upstream client secret, a `jwt_signing_key` passphrase, or key bytes, and
returns the signing key, the storage encryption key, and the name of the
storage directory:

```rust
use fastmcp_oauth::keys::{KeySource, ServerKeys};

let keys = ServerKeys::derive(KeySource::UpstreamClientSecret("upstream-client-secret"))?;
assert_eq!(keys.storage_dir(), "a98b077275f7");
# Ok::<(), fastmcp_oauth::ConfigError>(())
```

## Host and Origin checks

The routes are served behind the same
[Host and Origin checks](running.md#host-and-origin-checks) as the MCP
endpoint. The metadata routes are public metadata, so a GET, HEAD, or
OPTIONS request to them skips the endpoint's extra check that an `Origin`
names the `Host`: on a server bound to every interface, a browser client
on another origin can read them, with the CORS headers Python sends. On a
loopback bind, the DNS rebinding checks still refuse another origin, as
Python's do. `/authorize`, `/token`, `/register`, and `/revoke` get every
check, so a page on another origin cannot post to them; the token
endpoint answers a CORS preflight, as Python's does, but the request that
follows it is refused. See
[Host and Origin checks on the auth routes](auth.md#host-and-origin-checks-on-the-auth-routes).

## Differences from Python FastMCP

These are deliberate. Each one is stricter than Python or fixes a
behavior of Python's that keeps a client from working:

- `iss` is in redirects by default. Python's base server leaves it out;
  its OAuth proxy adds it.
- The identity assertion grant is for confidential clients unless
  `identity_assertion_public_clients(true)`. Python lets any client that
  registered for the grant use it.
- Codes and tokens are for this server's MCP endpoint: an authorization
  or identity assertion request for another resource gets
  `invalid_target`, and an access token for another resource, or for
  none, is refused. Python passes on whatever resource the request names
  and does not check it.
- A redirect URI, in a request, a registration, or a document, has at
  most 2048 characters, and a longer one is refused with pydantic's
  `URL should have at most 2048 characters`. A redirect URI pattern with
  more than 2048 characters or more than 8 runs of `*` matches nothing.
  Matching a URI against a pattern costs the product of their lengths, so
  without the limits one request could hold a worker thread for minutes.
  Python's `AnyUrl` has no limit.
- Registration refuses redirect URIs the client's `application_type` may
  not use, such as `javascript:` or http on a host that is not loopback.
  Python registers any URI that parses, and checks the type only for its
  OAuth proxy's clients.
- Registration does not store `jwks` or `jwks_uri`, which the server
  never reads, since it refuses `private_key_jwt` registrations, and reads
  at most 64 KiB. Python stores both and reads up to 4 MiB.
- `/revoke` requires a `client_secret` member only from a client
  registered for `client_secret_post`. A public client revokes with its
  `client_id` alone, and a `client_secret_basic` client with its `Basic`
  header. The MCP SDK's `RevocationRequest` requires the member, which may
  be empty, from every client, so a client that follows RFC 7009 gets 400
  and its token stays valid.
- `InMemoryOAuthProvider` keeps the SHA-256 hash of a client's secret in
  `ClientInfo::client_secret_sha256`, in lowercase hex as Go's store
  backend does, and `get_client` returns the hash without the secret.
  Python's keeps the secret.
- `InMemoryOAuthProvider` removes only an expired access token when it is
  presented. Python's also removes its refresh token, which makes the
  person log in again.
- `InMemoryOAuthProvider` revokes the tokens of a code or refresh token
  that is presented again. Python's does not detect reuse.
- A client ID metadata document URL with a user, a password, a
  fragment, or a `.` or `..` path segment is not a document client ID, as
  the draft says. Python resolves it, so
  `https://bank.example@evil.example/c.json` shows the bank's name on a
  consent page for a document evil.example serves.
- Document clients never get the identity assertion grant. The `jti` record is
  capped per client rather than for the whole server, where one client
  could fill it and lock every other client out for five minutes.
- Document and key set fetches are capped at 128 at once and a failure
  is remembered for 30 seconds; Python fetches again for every request.
- A cross-origin request to `/token`, `/register`, or `/revoke` is
  refused by the server's Origin check. Python sends CORS headers that let
  any origin call them.
- `InMemoryOAuthProvider` keeps the RFC 8707 `resource` of the
  authorization request on the code and the tokens it issues. Python's
  drops it.
- The unknown-client page is shorter than Python's, with the same
  message, client ID, and endpoints, and a content security policy that
  lets it load nothing but its own styles.
- URLs are normalized with version 2.5.9 of the `url` crate, which
  pydantic's `AnyUrl` also uses, at version 2.5.8 in Python FastMCP 4.2.8.
  The newer version percent-encodes `^` in an `http` or `https` path, and
  refuses a custom-scheme URL with `\` right after the port, such as
  `myapp://host:3000\x`.
- The base server does not serve the OAuth proxy, the consent page, or
  token issuing with JWTs; those come with the OAuth proxy.

These follow Python, though they look odd:

- The scopes of a request are split on single spaces, so `read  write`
  asks for an empty scope, which no client registered.
