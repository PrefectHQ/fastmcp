---
title: Authentication
description: Require a bearer token on every HTTP request, verify it as a JWT, by introspection, or against several sources, and serve the metadata that tells clients where to get one.
---

A server on a network needs to know who is calling it. MCP authorization
makes the server an OAuth 2.1 resource server: each HTTP request carries a
bearer token from an authorization server, and the server verifies the
token before it runs anything. fastmcp-rs does the resource-server half.
The `fastmcp-rs-auth` crate, whose library is `fastmcp_auth`, holds the
verifiers, and `FastMCP::auth` puts one in front of the HTTP endpoint:

```rust no_run
use fastmcp::{FastMCP, transport::HttpConfig};
use fastmcp_auth::{JwtVerifier, RemoteAuthProvider};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let verifier = JwtVerifier::builder()
        .jwks_uri("https://auth.example.com/.well-known/jwks.json")
        .issuer("https://auth.example.com")
        .audience("https://api.example.com/mcp")
        .required_scopes(["notes:read"])
        .build()?;
    let auth = RemoteAuthProvider::builder(verifier)
        .authorization_server("https://auth.example.com")
        .base_url("https://api.example.com")
        .build()?;
    let config = HttpConfig::default().host("0.0.0.0");
    FastMCP::new("notes").auth(auth).run_http(config).await?;
    Ok(())
}
```

Add the crate next to `fastmcp-rs`:

```toml
[dependencies]
fastmcp-rs = { git = "https://github.com/prefectlabs/fastmcp-rs" }
fastmcp-rs-auth = { git = "https://github.com/prefectlabs/fastmcp-rs" }
```

Authentication covers HTTP only. Over stdio there is no bearer token, as
the MCP spec says, and the server serves every request it gets; a server
started by a desktop host is protected by the host that starts it.

The rest of this page covers:

| Provider | What it verifies |
| --- | --- |
| `JwtVerifier` | JWTs signed with a key from a JSON Web Key Set, a PEM public key, or a shared secret. |
| `IntrospectionTokenVerifier` | Opaque tokens, by asking the authorization server's RFC 7662 introspection endpoint. |
| `RemoteAuthProvider` | Tokens from a verifier, and serves the RFC 9728 metadata that names the authorization server. |
| `MultiAuth` | Tokens from any of several providers, with the source named in the client ID. |
| `StaticTokenVerifier`, `DebugTokenVerifier` | Tokens from a fixed table or a function, for development and tests. |

Each provider is the port of the Python FastMCP class of the same name,
and judges a token as Python does unless
[Differences from Python FastMCP](#differences-from-python-fastmcp) says
otherwise. The tests replay tokens, introspection responses, and HTTP
requests that Python FastMCP 4.2.8 judged, and expect the same verdicts.

## What a client sees

The server answers a request it does not serve with an RFC 6750 challenge
in the `WWW-Authenticate` header, which tells the client what to do next.
For the `RemoteAuthProvider` above, a request with no token gets 401, an
empty body, and:

```text
WWW-Authenticate: Bearer scope="notes:read", resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"
```

A client reads `resource_metadata`, fetches that document, finds the
authorization server there, and starts the OAuth flow. The challenge
carries `resource_metadata` only when a provider route serves that URL, so
a verifier on its own sends `scope` alone, and with no required scopes the
challenge is the bare word `Bearer`. A token in another scheme, such as
`Basic`, counts as no token, and so does an `access_token` query
parameter, which MCP forbids.

A token that does not verify, has expired, or lacks a scope that the
verifier requires gets 401, `Content-Type: application/json`, and the
same challenge with an error:

```text
WWW-Authenticate: Bearer error="invalid_token", error_description="Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. Your client should automatically re-register and obtain new tokens.", scope="notes:read", resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"

{"error": "invalid_token", "error_description": "Authentication failed. The provided bearer token is invalid, expired, or no longer recognized by the server. To resolve: clear authentication tokens in your MCP client and reconnect. Your client should automatically re-register and obtain new tokens."}
```

A verified token that lacks one of the provider's required scopes gets
403 with `error="insufficient_scope"` and the description
`Required scope: notes:read`. A custom provider that returns
`VerifyError::Unavailable` because it cannot tell whether a token is valid
gets the request a 500 with the body `Internal Server Error`, so the client
keeps a token that may be good. The verifiers in `fastmcp-rs-auth` never
do: like Python's, they refuse a token they cannot check, so an
introspection endpoint that is down gets 401.

The endpoint serves POST and DELETE. Any other method gets 405 before the
token is checked, as from Python FastMCP's stateless app. The reason a token was refused is logged at `debug` level through
`tracing` and never sent to the client.

This example serves a server with a fixed token table and checks the
challenge and the error:

```rust
use fastmcp::FastMCP;
use fastmcp_auth::{StaticToken, StaticTokenVerifier};
use tokio::{net::TcpListener, sync::oneshot};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let verifier = StaticTokenVerifier::new([
        ("dev-token", StaticToken::new("dev-client", ["notes:read"])),
    ])
    .required_scopes(["notes:read"]);
    let server = FastMCP::new("notes").auth(verifier);

    let listener = TcpListener::bind("127.0.0.1:0").await?;
    let url = format!("http://{}/mcp", listener.local_addr()?);
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let config = fastmcp::transport::HttpConfig::default();
        server.serve_http(listener, config, async move { drop(stopped.await) }).await
    });

    let http = reqwest::Client::new();
    let anonymous = http.post(&url).body("{}").send().await?;
    assert_eq!(anonymous.status(), 401);
    assert_eq!(anonymous.headers()["www-authenticate"], r#"Bearer scope="notes:read""#);

    let wrong = http.post(&url).bearer_auth("not-a-token").body("{}").send().await?;
    assert_eq!(wrong.status(), 401);
    assert!(wrong.text().await?.starts_with(r#"{"error": "invalid_token""#));

    stop.send(()).ok();
    serving.await??;
    Ok(())
}
```

To decide which tools, resources, and prompts each caller may see and use,
by scope, role, or tag, see [Auth checks](auth-checks.md).

## Reading the token in a handler

`ctx.access_token()` returns the verified `AccessToken` of the request, or
`None` over stdio and in memory. It holds the `client_id`, the granted
`scopes`, `expires_at` in seconds since the Unix epoch, the `subject`, the
token's `claims`, and, behind `MultiAuth`, the `original_client_id`. Its
`Debug` output leaves out the token itself:

```rust
use std::collections::HashMap;

use fastmcp::{Context, FastMCP, client::Client, tools::Tool};
use serde_json::json;

fn caller(ctx: &Context) -> String {
    match ctx.access_token() {
        Some(token) => format!("{} with {}", token.client_id, token.scopes.join(" ")),
        None => "an unauthenticated caller".to_owned(),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let whoami = Tool::new("whoami", |ctx: Context, _: HashMap<String, String>| async move {
        caller(&ctx)
    });
    let client = Client::connect(&FastMCP::new("notes").tool(whoami)).await?;

    // In memory there is no bearer token.
    let result = client.call_tool("whoami", json!({})).await?;
    assert_eq!(result.text(), Some("an unauthenticated caller"));
    client.close().await?;
    Ok(())
}
```

## JWT verification

`JwtVerifier` verifies JWTs against a key from one of three places:

- `jwks_uri`: a JSON Web Key Set that the verifier fetches and keeps. This
  is what most identity providers publish, and it lets them rotate keys.
- `public_key`: a PEM public key, for RSA, EC, and Ed25519 algorithms.
- `public_key` with an HS256, HS384, or HS512 algorithm: a shared secret.
  The builder refuses a PEM public key as a secret, and refuses HS
  algorithms with a key set.

Give exactly one of `jwks_uri` and `public_key`; `build` returns a
`ConfigError` otherwise. The algorithm defaults to RS256, and a token must
use the configured one: a token whose `alg` header names another
algorithm, such as `none` or HS256 on an RS256 verifier, is refused, so a
public key can never be used as an HMAC secret.

| Algorithm | Key |
| --- | --- |
| `HS256`, `HS384`, `HS512` | A shared secret. |
| `RS256`, `RS384`, `RS512` | RSA, PKCS #1 v1.5. |
| `PS256`, `PS384`, `PS512` | RSA-PSS, with a salt as long as the hash. |
| `ES256`, `ES384` | ECDSA on P-256 and P-384. |
| `EdDSA`, `Ed25519` | Ed25519. A token must name the same one of the two as the verifier. |

Python FastMCP also verifies ES512 and Ed448. The `jsonwebtoken` crate
cannot, so `"ES512".parse::<Algorithm>()` and `"Ed448".parse::<Algorithm>()`
fail rather than building a verifier that refuses every token.

The verifier checks the claims in Python's order:

- `exp` must not have passed. A token without `exp` does not expire.
- `nbf` may be at most 30 seconds in the future, which allows for an
  issuer whose clock runs ahead.
- `iss` must be one of the issuers given to `issuer`, when there are any.
- `aud`, a string or a list, must name one of the audiences given to
  `audience`, when there are any. See [Audience](#audience).
- The token must grant every scope given to `required_scopes`. Scopes come
  from the `scope` claim, a space-separated string or a list, or else from
  `scp`.

The verified token's client ID is the first of `client_id`, `azp`, and
`sub` that is set, or `unknown`.

`FakeIdp` from [Testing](#testing) serves a key set, so this example runs
without a network:

```rust
use std::time::Duration;

use fastmcp::auth::AuthProvider;
use fastmcp_auth::{JwtVerifier, testing::FakeIdp};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let idp = FakeIdp::start().await?;
    let verifier = JwtVerifier::builder()
        .jwks_uri(idp.jwks_uri())
        .issuer(idp.url())
        .audience("https://api.example.com/mcp")
        .required_scopes(["notes:read"])
        .jwks_refresh_interval(Duration::ZERO)
        .build()?;

    let claims = json!({
        "iss": idp.url(),
        "aud": "https://api.example.com/mcp",
        "sub": "user-1",
        "client_id": "notes-app",
        "scope": "notes:read notes:write",
    });
    let verified = verifier.verify_token(&idp.token(&claims)).await?;
    assert_eq!(verified.client_id, "notes-app");
    assert_eq!(verified.scopes, ["notes:read", "notes:write"]);

    // A key the identity provider adds is fetched when a token names it.
    idp.rotate();
    assert!(verifier.verify_token(&idp.token(&claims)).await.is_ok());
    Ok(())
}
```

### The key set cache

The verifier fetches the key set on the first token, and keeps it for one
hour. A token whose `kid` is not in the cached set makes it fetch the whole
set again, so a key the identity provider rotates in works at once. Such
fetches, failed ones included, are at least `jwks_refresh_interval` apart,
30 seconds by default, so a flood of tokens with made-up key IDs costs at
most one fetch per interval; between fetches those tokens are refused. One
fetch runs at a time, as its own task, and every token that needs it waits
for its result; a token whose key is cached never waits. A fetch runs to
its end even when the client whose token started it hangs up, and a token
whose client hangs up while it waits leaves nothing behind.

A fetched set replaces the cached one, so a key the provider retires stops
verifying. A key of another type than the algorithm's, or one that is not
valid, is skipped, so one unusual key does not refuse every token. A key
without a `kid` serves tokens without one when it is the only key. A key
set that cannot be fetched or parsed refuses the token, as in Python, and
keeps the cached keys.

A fetch fails after `timeout`, 10 seconds by default as in Python, whatever
the client, so a key set endpoint that never answers cannot hold tokens
for good. The default client follows no redirects, and a fetch reads at
most 1 MiB. `http_client` replaces the client; its own timeouts apply too,
and the shorter limit wins. When the key set URL comes
from untrusted input, such as a client's metadata document, turn on
`ssrf_safe`, which fetches through the [SSRF-safe fetcher](#fetching-urls-from-untrusted-input)
with a 64 KiB cap and a 30-second limit on the whole fetch. `ssrf_safe`
cannot be combined with `http_client`.

### Audience

The audience claim says which service a token was issued for. The MCP
authorization spec says servers "MUST validate that access tokens were
issued specifically for them as the intended audience". Without that
check, any token the same authorization server issued for another service,
such as one a different MCP server received from its users, also works on
yours.

`JwtVerifier` follows Python FastMCP: with no `audience`, it accepts a
token for any audience. It logs a warning through `tracing` when it is
built that way. Configure the audience your authorization server puts in
tokens for this server, usually the resource URL:

```rust
use fastmcp::auth::AuthProvider;
use fastmcp_auth::{JwtVerifier, testing::RsaKeyPair};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let key = RsaKeyPair::generate("key-1");
    let verifier = JwtVerifier::builder()
        .public_key(key.public_key_pem())
        .audience("https://api.example.com/mcp")
        .build()?;

    let ours = key.token(&json!({"sub": "user-1", "aud": "https://api.example.com/mcp"}));
    let theirs = key.token(&json!({"sub": "user-1", "aud": "https://billing.example.com"}));
    assert!(verifier.verify_token(&ours).await.is_ok());
    assert!(verifier.verify_token(&theirs).await.is_err());
    Ok(())
}
```

`IntrospectionTokenVerifier` warns the same way when it has no audience.

## Token introspection

Some authorization servers issue opaque tokens, which only they can read.
`IntrospectionTokenVerifier` asks the server's RFC 7662 introspection
endpoint about each token, authenticating with its own client ID and
secret:

```rust
use std::time::Duration;

use fastmcp::auth::AuthProvider;
use fastmcp_auth::{IntrospectionTokenVerifier, testing::FakeIdp};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let idp = FakeIdp::start().await?;
    idp.require_client("notes-api", "the client secret");
    idp.activate("opaque-1", json!({"active": true, "client_id": "notes-app", "scope": "notes:read"}));
    idp.activate("opaque-2", json!({"active": "true", "client_id": "notes-app"}));

    let verifier = IntrospectionTokenVerifier::builder(
        idp.introspection_url(),
        "notes-api",
        "the client secret",
    )
    .cache_ttl(Duration::from_secs(60))
    .build()?;

    assert_eq!(verifier.verify_token("opaque-1").await?.scopes, ["notes:read"]);
    // active must be the JSON boolean true.
    assert!(verifier.verify_token("opaque-2").await.is_err());
    assert!(verifier.verify_token("never-issued").await.is_err());
    Ok(())
}
```

The response must be 200 with `active` set to `true`; `exp`, when present,
must not have passed; `aud` must name a configured audience, when there are
any; and the token must grant the required scopes. The client ID is
`client_id`, or else `sub`, or else `unknown`. Every failure refuses the
token, an endpoint that cannot be reached included, as in Python.

| Option | Default | What it does |
| --- | --- | --- |
| `client_auth_method` | `ClientSecretBasic` | Sends the credentials in an HTTP Basic header, or with `ClientSecretPost`, in the form body. |
| `timeout` | 10 seconds | The limit on each request, whatever the client. |
| `cache_ttl` | zero | How long a successful answer is reused, never past the token's `exp`. Zero asks on every request, so a revoked token stops working at once. |
| `max_cache_size` | 10,000 | The most cached answers. A full cache drops expired answers, then the oldest. Tokens are cached by their SHA-256, and failures are never cached. |
| `http_client` | | A client in place of one with `timeout` that follows no redirects. |

## Remote authorization servers

For vendor defaults, see [Remote identity providers](remote-providers.md).
If you configure a `JwtVerifier` directly, `permissions_claim("permissions")`
adds Auth0 permissions before checking required scopes. The
`resource_audience` method takes a Tokio watch receiver for the mounted URL.
It requires that URL in `aud` alongside any configured audience.

`RemoteAuthProvider` is what a server that trusts an outside authorization
server, such as Auth0, Okta, Keycloak, or Microsoft Entra ID, usually
wants. It verifies tokens with the verifier you give it, and serves the
RFC 9728 protected resource metadata that tells a client which
authorization server to go to. For an endpoint at `/mcp` and the base URL
`https://api.example.com`, it serves
`/.well-known/oauth-protected-resource/mcp`:

```json
{"resource":"https://api.example.com/mcp","authorization_servers":["https://auth.example.com"],"scopes_supported":["notes:read"],"bearer_methods_supported":["header"],"resource_name":"Notes API"}
```

The metadata is served with `Cache-Control: public, max-age=3600` and CORS
headers that let a page on any origin read it, as Python FastMCP serves it.
`fastmcp::auth::protected_resource_metadata_url` gives the metadata URL of
a resource URL, and `fastmcp_auth::resource_url` builds the resource URL
from a base URL and the endpoint's path.

| Builder method | What it sets |
| --- | --- |
| `authorization_server` | An issuer the metadata names. At least one is required. |
| `base_url` | The server's public URL. Required. |
| `resource_base_url` | The base of the advertised resource URL, in place of `base_url`, for a server behind a proxy that rewrites paths. It does not set the verifier's audience. |
| `required_scopes` | The scopes every request needs, in place of the verifier's. |
| `scopes_supported` | The scopes the metadata advertises, in place of the verifier's. |
| `challenge_scopes` | The scopes a challenge asks for, in place of the required scopes. |
| `resource_name`, `resource_documentation` | A name and a documentation URL for people. |
| `authorization_server_metadata_url` | Also serves `/.well-known/oauth-authorization-server`, forwarded from this URL. |

Three lists of scopes are involved, because an authorization server may
name a scope differently in a request than in the token it issues.
Microsoft Entra ID, for example, asks clients to request
`api://notes/read` and puts `read` in the token. The verifier checks
`required_scopes` against the token, `challenge_scopes` tells the client
what to request, and `scopes_supported` is what the metadata advertises:

```rust
use fastmcp::auth::AuthProvider;
use fastmcp_auth::{JwtVerifier, RemoteAuthProvider};

fn main() -> Result<(), fastmcp_auth::ConfigError> {
    let verifier = JwtVerifier::builder()
        .jwks_uri("https://login.microsoftonline.com/tenant/discovery/v2.0/keys")
        .issuer("https://login.microsoftonline.com/tenant/v2.0")
        .audience("api://notes")
        .build()?;
    let provider = RemoteAuthProvider::builder(verifier)
        .authorization_server("https://login.microsoftonline.com/tenant/v2.0")
        .base_url("https://api.example.com")
        .required_scopes(["read"])
        .challenge_scopes(["api://notes/read"])
        .scopes_supported(["api://notes/read"])
        .build()?;

    assert_eq!(provider.challenge_scopes(None), ["api://notes/read"]);
    assert_eq!(provider.resource_url("/mcp").as_deref(), Some("https://api.example.com/mcp"));
    Ok(())
}
```

Some clients look for the authorization server's RFC 8414 metadata on the
resource server itself. `authorization_server_metadata_url` makes the
provider serve `/.well-known/oauth-authorization-server` with the document
from the first of its URLs that answers, as Python FastMCP's Auth0 and
Descope providers do. The document is cached for five minutes. After a
failed fetch the provider serves the last document it had, and no request
fetches again for five seconds; with no document it answers 500 with
`{"error":"server_error","error_description":"Failed to fetch authorization server metadata"}`.
`authorization_server_name` replaces `authorization server` in that text.
A fetch fails after `timeout`, 5 seconds by default as in Python, whatever
the client, and `http_client` replaces the client, which otherwise follows
no redirects. One fetch runs at a time, as its own task, so neither a
client that hangs up nor a burst of requests during a slow fetch leaves
work behind.

### Host and Origin checks on the auth routes

`run_http` and `serve_http` serve the provider's routes from the root,
next to the MCP endpoint, behind the [Host and Origin
checks](running.md#host-and-origin-checks). A GET, HEAD, or OPTIONS request
to a public metadata route gets Python FastMCP's checks alone, without the
endpoint's extra check that an `Origin` names the `Host`, so a browser
client on another origin can read the metadata and send its CORS
preflight. Every other request to a provider route, a POST to the metadata
route included, gets the same checks as the endpoint. A provider marks a
route as public metadata with `AuthRoute::public`; a route made with
`AuthRoute::new` is never exempt.

An application that mounts the endpoint in its own router with
`http_service_with(&config)` serves the provider's routes with
`FastMCP::auth_routes(&config)`, an axum router to merge at its root. The
routes get the same checks as under `run_http`, with the Host and Origin
rules that `config` gives the endpoint, and the same exemption for reading
public metadata. `HttpConfig::host_origin_protection(false)` turns them
off, for an application behind a proxy that does its own checks.

Each route is matched at its exact path. Two routes at one path, or a path
that axum would read as a pattern (a segment that starts with `:` or `*`,
or a `{` or `}`), make `auth_routes`, `run_http`, and `serve_http` return
`Error::InvalidAuthRoute`. The providers refuse a `base_url` with such a
segment when they are built.

## Several token sources

`MultiAuth` accepts tokens from several providers: an optional server, such
as an OAuth proxy that signs people in, and any number of verifiers, such
as a `JwtVerifier` for machine clients. It tries the server first, then
each verifier in order, and the first that verifies the token wins. When
none does, and a source returned `VerifyError::Unavailable`, the request
fails with 500 rather than 401. Only a custom provider returns that: the
verifiers in this crate refuse a token they cannot check, an endpoint that
is down included.

The client ID of a verified token names its source, so two sources cannot
present the same principal. It is the compact JSON list of the source ID,
the client ID the source reported, the token's issuer, and its subject.
The client ID the source reported is in `original_client_id`:

```rust
use fastmcp::auth::AuthProvider;
use fastmcp_auth::{MultiAuth, StaticToken, StaticTokenVerifier};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let machines = StaticTokenVerifier::new([("ci-token", StaticToken::new("ci-bot", ["deploy"]))]);
    let people = StaticTokenVerifier::new([
        ("ada-token", StaticToken::new("notes-app", ["read"]).subject("ada")),
    ]);
    let auth = MultiAuth::builder()
        .named_verifier("machines", machines)
        .named_verifier("people", people)
        .build()?;

    let ci = auth.verify_token("ci-token").await?;
    assert_eq!(ci.client_id, r#"["machines","ci-bot",null,null]"#);
    assert_eq!(ci.original_client_id.as_deref(), Some("ci-bot"));

    let ada = auth.verify_token("ada-token").await?;
    assert_eq!(ada.client_id, r#"["people","notes-app",null,"ada"]"#);
    Ok(())
}
```

A source added with `verifier` or `server` instead of a `named_` method
gets an ID derived from its configuration, such as a `JwtVerifier`'s
issuer and key set URL: `configured:` and a SHA-256 in hex, the same ID
Python FastMCP gives the same configuration, and the same across restarts.
`fastmcp_auth::source_id` computes it. Source IDs must be unique, so name
two sources with the same configuration.

The server serves the routes and the metadata, and its required scopes
apply unless `required_scopes` replaces them. With no server, `MultiAuth`
serves no routes; set `base_url` if challenges should name a resource.

## Development and tests

`StaticTokenVerifier` accepts the tokens in a fixed table, each with its
client ID, scopes, optional expiry, and optional subject.
`DebugTokenVerifier` accepts any token that is not blank, or any token a
function you give it accepts, as one client with fixed scopes. Neither is
for production: the first keeps tokens in the program as plain text, and
the second checks only what its function checks.

```rust
use fastmcp::auth::AuthProvider;
use fastmcp_auth::DebugTokenVerifier;

#[tokio::main]
async fn main() {
    let verifier = DebugTokenVerifier::new()
        .validate(|token| async move { token.starts_with("dev-") })
        .client_id("dev-client")
        .scopes(["notes:read"]);

    assert_eq!(verifier.verify_token("dev-1").await.unwrap().client_id, "dev-client");
    assert!(verifier.verify_token("prod-1").await.is_err());
}
```

### Testing

The `testing` feature adds `fastmcp_auth::testing`, with two helpers for
tests and local development:

- `RsaKeyPair` generates a 2048-bit RSA key, signs RS256 tokens with any
  claims, and gives its public key as PEM or as a JWK.
- `FakeIdp` is an identity provider on a loopback port. It serves a key
  set at `jwks_uri()`, RFC 8414 metadata at `metadata_url()`, and an
  introspection endpoint at `introspection_url()`. `token` signs with the
  current key, `rotate` adds a key and `retire` drops the old ones,
  `activate` makes introspection answer for a token, `require_client` makes
  introspection check the caller's credentials, `requests` counts the
  requests to an endpoint, and `set_fault` makes every endpoint answer 500
  (`Fault::ServerError`), with a body that is not JSON
  (`Fault::MalformedJson`), with keys under other key IDs
  (`Fault::WrongKeyId`), or never (`Fault::Slow`).

```toml
[dev-dependencies]
fastmcp-rs-auth = { git = "https://github.com/prefectlabs/fastmcp-rs", features = ["testing"] }
```

## Fetching URLs from untrusted input

`fastmcp_auth::ssrf::Fetcher` fetches a URL that a client or a token
names, such as a key set URL or a client metadata document, without
reaching addresses inside your own network. It is the port of Python
FastMCP's `ssrf` module, and refuses:

- any URL that is not `https`;
- a host that resolves to any address that is not public unicast:
  loopback, private, link-local, shared address space, documentation
  ranges, multicast, the deprecated IPv6 site-local range `fec0::/10`, and
  IPv6 forms that carry such an IPv4 address (IPv4-mapped, 6to4, Teredo,
  NAT64, IPv4-compatible, and ISATAP);
- redirects, proxies, a body over `max_size` (5120 bytes by default), and
  a response head over 100 header fields.

The fetcher checks the addresses when it resolves the host, then connects
only to those addresses and checks each again when it connects, so a
second DNS answer, as in DNS rebinding, cannot move the connection to a
private address. Each connect and read has a timeout, 10 seconds by
default, and the whole fetch has another, 30 seconds by default.
`ssrf::is_allowed` answers for one address.

`Fetcher::connect_gate` takes a `ConnectGate`, which the fetcher asks
before each fetch connects, with the addresses it checked. The gate
returns a value the fetch holds until it ends, or a refusal, which the
fetch returns as `ssrf::Error::Limited`. The client metadata document
manager uses one to cap the fetches running against each address. A
fetch through a trusted proxy, below, resolves nothing and does not ask
the gate.

```rust
use std::net::IpAddr;

use fastmcp_auth::ssrf::{self, Fetcher};

#[tokio::main]
async fn main() {
    let fetcher = Fetcher::default().max_size(64 * 1024);
    let plain = fetcher.fetch("http://example.com/jwks.json").await;
    assert!(matches!(plain, Err(ssrf::Error::Unsafe(_))));
    let loopback = fetcher.fetch("https://127.0.0.1/jwks.json").await;
    assert!(matches!(loopback, Err(ssrf::Error::Unsafe(_))));

    let metadata: IpAddr = "169.254.169.254".parse().unwrap();
    assert!(!ssrf::is_allowed(metadata));
}
```

Where a trusted outbound proxy is the only way out of the network, set
`FASTMCP_SSRF_TRUST_PROXY=true`. The fetcher then skips its own DNS and
address checks and sends every fetch through the proxy that `HTTPS_PROXY`
or `ALL_PROXY` names, which must be an `http` or `https` URL; it ignores
`NO_PROXY`, and refuses a fetch when no proxy is set. The protection then
depends on what the proxy refuses.

## Writing a provider

`fastmcp::auth::AuthProvider` is the trait every provider implements. Only
`verify_token` is required; it returns the `AccessToken`, or a
`VerifyError::Invalid` for a token that is not valid, which gets 401, or a
`VerifyError::Unavailable` when it cannot tell, which gets 500. The other
methods have Python's defaults: `required_scopes`, `scopes_supported`,
`challenge_scopes`, `resource_url`, `routes`, `well_known_routes`, and
`source_descriptor`, which `MultiAuth` hashes into a source ID.
`DynAuthProvider` holds any provider behind one type.

```rust
use fastmcp::{
    AccessToken, FastMCP,
    auth::{AuthProvider, VerifyError},
};

struct ApiKeys;

impl AuthProvider for ApiKeys {
    async fn verify_token(&self, token: &str) -> Result<AccessToken, VerifyError> {
        match token {
            "key-1" => Ok(AccessToken::new(token, "reporting-job", ["notes:read".to_owned()])),
            _ => Err(VerifyError::invalid("unknown API key")),
        }
    }

    fn required_scopes(&self) -> Vec<String> {
        vec!["notes:read".to_owned()]
    }
}

fn main() {
    let _server = FastMCP::new("notes").auth(ApiKeys);
}
```

## Differences from Python FastMCP

These are deliberate, and each one refuses something Python accepts:

- Introspection counts a token as active only when `active` is the JSON
  boolean `true`, as RFC 7662 says. Python accepts any value it treats as
  true, such as the string `"false"`.
- The SSRF fetcher refuses the deprecated IPv6 site-local range
  `fec0::/10`, which Python allows.
- A `client_id`, `azp`, or `sub` claim that is a list or an object with
  members refuses the token. Python accepts it and writes its client ID
  with `repr`, which no issuer relies on.
- ES512 and Ed448 are not supported.
- A key set, metadata, or introspection fetch fails after its `timeout`
  even with an application client that has none. Python relies on the
  client's own timeout, which an `httpx.AsyncClient` has by default.
- A failed forward of authorization server metadata answers 500 without
  the upstream error, which can name internal addresses; Python includes
  it. The error is logged instead.
- Only reads of public metadata routes skip the endpoint's check that an
  `Origin` names the `Host`. Python's guard applies the same checks to all
  of its auth routes.
- Scopes and other values in a `WWW-Authenticate` challenge are written as
  HTTP quoted strings, with `"` and `\` escaped, so a scope cannot add a
  parameter to the challenge.

`JwtVerifier` verifies with `aws-lc-rs` directly and never installs
`jsonwebtoken`'s process-wide crypto provider, so an application that
turns on `jsonwebtoken`'s `rust_crypto` feature can install whichever
provider it wants, before or after building a verifier.

The `fastmcp-rs-auth` crate covers the resource server. A server that
issues its own tokens uses the `fastmcp-rs-oauth` crate, which
[Authorization server](authorization-server.md) describes. The OAuth
proxy and the named identity providers are not part of either yet.
