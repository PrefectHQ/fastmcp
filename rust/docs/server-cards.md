---
title: Server Cards
description: Publish a JSON document that tells a client where a server is and how to connect, before the client opens a connection.
---

A Server Card is a small JSON document that describes a remote MCP server:
its name, version, endpoint, and the protocol versions it speaks. A client
or a registry reads it with one GET, before it opens a connection, so an
IDE can configure itself from a domain and a registry can index a server
without running it. SEP-2127 defines cards, and the Server Card extension's
`schema.ts` is the source of truth for their shape. A card says nothing about
tools, resources, or prompts, because those change with the caller and are
always listed live.

## Publishing a card

`FastMCP::server_card` turns the card on. It takes a `ServerCardConfig`
with the parts the server cannot work out for itself: a name in reverse-DNS
form and a description of at most 100 characters.

```rust
use axum::{body::Body, http::Request};
use fastmcp::{FastMCP, transport::{HttpConfig, card::ServerCardConfig}};
use serde_json::{Value, json};
use tower::ServiceExt;

#[tokio::main]
async fn main() {
    let mcp = FastMCP::new("weather")
        .version("1.2.3")
        .server_card(ServerCardConfig::new("com.example/weather", "Forecasts for any city."));
    let service = mcp.http_service_with(&HttpConfig::default()).unwrap();

    let request = Request::get("/server-card")
        .header("host", "localhost:8000")
        .body(Body::empty())
        .unwrap();
    let response = service.oneshot(request).await.unwrap();

    assert_eq!(response.headers()["content-type"], "application/mcp-server-card+json");
    let body = http_body_util::BodyExt::collect(response.into_body()).await.unwrap().to_bytes();
    let card: Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(card["remotes"][0]["url"], "http://localhost:8000/mcp");
    assert_eq!(card["version"], "1.2.3");
    assert_eq!(card["remotes"][0]["supportedProtocolVersions"], json!(["2026-07-28"]));
}
```

`run_http` and `serve_http` serve the card at the endpoint's path plus
`/server-card`, so `https://host/mcp` has its card at
`https://host/mcp/server-card`. A service that an application mounts with
`http_service_with` answers the card at the endpoint's path plus
`/server-card` and at `/server-card` alone, which is what it sees when the
application nests it under the endpoint's path. A configured endpoint path
that itself ends in `/server-card` is an error when the server has a card. Serving fails with `Error::InvalidServerCard` when the
configuration cannot make a valid card, such as a name with no slash.

The server fills in the rest from what `server/discover` reports, on every
request, so the card never contradicts the live server:

| Card field | Value |
| --- | --- |
| `version` | The server's version, the same as in `serverInfo`. |
| `remotes[0].supportedProtocolVersions` | The versions in `supportedVersions`, which for fastmcp-sdk is `["2026-07-28"]`. |
| `remotes[0].url` | The `url` of the configuration or, when it has none, `<scheme>://<Host><endpoint path>` from the request. |

Set `url` on any server that a proxy fronts or that binds a public
address, because a client connects to the URL the card names and caches the
card. Without `url`, the card names the request's scheme as the server sees
it, which is `http` behind a proxy that ends TLS, and its `Host` header,
which must be a plain host with an optional port or the card request gets
400. `X-Forwarded-*` headers are ignored, because the server cannot tell a
trusted proxy from a client. Without `url`, the response has `Vary: Host`. The configuration also sets `title`,
`website_url`, `repository`, `icon`, the remote's `header` and `variable`
entries that a client prompts its user for, `extension_info` for an
extension that defines information for the endpoint, and `meta`.

## What the endpoint answers

| Request | Response |
| --- | --- |
| `GET` | 200 with the card as `application/mcp-server-card+json`, `Cache-Control: public, max-age=3600`, and an `ETag` that is a hash of the body. |
| `GET` with a matching `If-None-Match` | 304 with the same headers and no body. |
| `GET` with an `Accept` that allows none of `*/*`, `application/*`, `application/json`, and the card's type, where a range with `q=0` is refused and media types compare without regard to case | 406. |
| `HEAD` | The headers of the GET and no body. |
| `OPTIONS` | 204 with the CORS headers. |
| Any other method | 405 with `Allow: GET, HEAD, OPTIONS`. |

Every response carries the CORS headers that the extension requires, so a
browser client on any origin can read the card:

```text
Access-Control-Allow-Origin: *
Access-Control-Allow-Methods: GET
Access-Control-Allow-Headers: Content-Type, If-None-Match
Access-Control-Expose-Headers: ETag
```

A card is public by design, so reading it needs no bearer token, even when
the server has an auth provider. It does get the Host and Origin checks
that [Running](running.md#host-and-origin-checks) describes, in the form
that a public route gets: Python FastMCP's rules, without the spec's extra
check that an `Origin` names the `Host`. On a loopback bind a page on
another origin is still refused, as it is for the endpoint. The extension
asks for HTTPS in production, which a proxy or your application provides.

Never put credentials, internal addresses, or per-user data in a card.

## The JSON shape

The types in `fastmcp::transport::card` are `ServerCard`, `Remote`,
`Repository`, `Icon`, `Input`, and `KeyValueInput`, which serialize with
serde under the JSON names below. They are fastmcp-sdk's own, in the shape of
the extension's `schema.ts`. `ServerCard::validate` checks the constraints
of its `schema.json`, and the test suite runs the extension's valid and
invalid examples through it. This is the card the example above serves,
and the shape the other fastmcp ports use:

```json
{
  "$schema": "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json",
  "name": "com.example/weather",
  "version": "1.2.3",
  "description": "Forecasts for any city.",
  "remotes": [
    {
      "type": "streamable-http",
      "url": "http://localhost:8000/mcp",
      "supportedProtocolVersions": ["2026-07-28"]
    }
  ]
}
```

| Field | Type | Rule |
| --- | --- | --- |
| `$schema` | string | Required. Exactly `https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json`. |
| `name` | string | Required. 3 to 200 characters, `<namespace>/<name>` with one slash: namespace characters `[a-zA-Z0-9.-]`, name characters `[a-zA-Z0-9._-]`. |
| `version` | string | Required. At most 255 characters, and not a range such as `^1.2.3`, `>=1.0`, `1.x`, or `1.*`. |
| `description` | string | Required. 1 to 100 characters. |
| `title` | string | 1 to 100 characters. |
| `websiteUrl` | string | A URI. |
| `repository` | object | `url` and `source`, both required; `subfolder` and `id` optional. |
| `icons` | array | Objects with `src` (required), `mimeType`, `sizes` (strings such as `48x48` or `any`), and `theme` (`light` or `dark`). |
| `remotes` | array | The endpoints, below. |
| `_meta` | object | Vendor data under reverse-DNS keys. |

A remote has `type` (`streamable-http` or `sse`) and `url`, which starts
with `http://`, `https://`, or a `{variable}` placeholder. It may also
have `headers`, an array of inputs with a `name`; `variables`, an object of
inputs by placeholder name; `supportedProtocolVersions`, an array of
strings; and `extensionsInfo`, an object by extension identifier, each key
with a prefix such as `io.modelcontextprotocol/events` and each value an
object. The presence of an `extensionsInfo` entry does not say the server
supports the extension. An input has `description`, `isRequired`,
`isSecret`, `format` (`string`, `number`, `boolean`, or `filepath`),
`default`, `placeholder`, `value`, and `choices`. Absent optional fields are
left out of the JSON, not written as `null`.

A client compares the card with `server/discover` once it connects and
trusts the live values where they differ; the card is advice for choosing
and configuring a connection, not a security boundary.
