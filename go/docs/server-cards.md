---
title: Server Cards
description: Publish a JSON document that tells a client where a server is and how to connect, before the client opens a connection.
---

A Server Card is a small JSON document that describes a remote MCP server:
its name, version, endpoint, and the protocol versions it speaks. A client
or a registry reads it with one GET, before it opens a connection, so an
IDE can configure itself from a domain and a registry can index a server
without running it. SEP-2127 defines cards, and the Server Card extension's
`schema.ts` is the source of truth for their shape. A card says nothing
about tools, resources, or prompts, because those change with the caller
and are always listed live. Python FastMCP does not serve cards.

## Publishing a card

`fastmcp.WithServerCard` turns the card on. It takes a
`fastmcp.ServerCardConfig` with the parts the server cannot work out for
itself: a name in reverse-DNS form and a description of at most 100
characters.

```go
func ExampleWithServerCard() {
	s := fastmcp.New("weather", fastmcp.WithVersion("1.2.3"), fastmcp.WithServerCard(fastmcp.ServerCardConfig{
		Name:        "com.example/weather",
		Description: "Forecasts for any city.",
	}))

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/mcp/server-card", nil))
	fmt.Println(rec.Header().Get("Content-Type"))
	fmt.Println(rec.Body)
	// Output:
	// application/mcp-server-card+json
	// {"$schema":"https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json","name":"com.example/weather","version":"1.2.3","description":"Forecasts for any city.","remotes":[{"type":"streamable-http","url":"http://localhost:8000/mcp","supportedProtocolVersions":["2026-07-28"]}]}
}
```

`Run` serves the card at the endpoint's path plus `/server-card`, so
`https://host/mcp` has its card at `https://host/mcp/server-card`. A
program that mounts `Handler` itself serves it with `s.Routes()`, which
[Running](running.md#inside-your-own-http-server) describes. Serving fails
before it starts when the configuration cannot make a valid card, such as a
name with no slash, and when the endpoint's own path ends in
`/server-card`.

The server fills in the rest from what `server/discover` reports, so the
card never contradicts the live server:

| Card field | Value |
| --- | --- |
| `version` | The server's version, the one `WithVersion` sets and `serverInfo` reports. |
| `remotes[0].supportedProtocolVersions` | The versions in `supportedVersions`, which for fastmcp-go is `["2026-07-28"]`. |
| `remotes[0].url` | The configuration's `URL` or, when it has none, `<scheme>://<Host><endpoint path>` from the request. |

Set `URL` on any server that a proxy fronts or that binds a public address,
because a client connects to the URL the card names and caches the card.
Without `URL`, the card names the request's scheme as the server sees it,
which is `http` behind a proxy that ends TLS, and its `Host` header, which
must be a host name, an IPv4 address, or an IPv6 address in brackets, with
an optional port from 1 to 65535, or the request for the card gets 400 Bad
Request. The card names an endpoint path with characters a URL cannot
carry, such as a space, escaped, as `/my%20mcp`. `X-Forwarded-*` headers are ignored, because the server
cannot tell a trusted proxy from a client. Without `URL`, the response has
`Vary: Host`. The configuration also sets `Title`, `WebsiteURL`,
`Repository`, `Icons`, the remote's `Headers` and `Variables` that a client
prompts its user for, `ExtensionsInfo` for an extension that defines
information for the endpoint, and `Meta`.

```go
func ExampleServerCardConfig() {
	card := fastmcp.ServerCardConfig{
		Name:        "com.example/weather",
		Description: "Forecasts for any city.",
		Title:       "Weather",
		// Set URL when a proxy fronts the server, so the card does not name
		// the address the server sees.
		URL: "https://weather.example.com/mcp",
		Headers: []fastmcp.ServerCardKeyValueInput{{
			Name:            "X-API-Key",
			ServerCardInput: fastmcp.ServerCardInput{Description: "Your API key.", IsRequired: true, IsSecret: true},
		}},
	}
	s := fastmcp.New("weather", fastmcp.WithVersion("1.2.3"), fastmcp.WithServerCard(card))

	routes, err := s.Routes()
	if err != nil {
		panic(err)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost:8000/mcp/server-card", nil))
	var served fastmcp.ServerCard
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		panic(err)
	}
	fmt.Println(served.Title, served.Remotes[0].URL, served.Remotes[0].Headers[0].Name)
	// Output: Weather https://weather.example.com/mcp X-API-Key
}
```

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
the server has an auth provider. It does get the `Host` and `Origin` checks
that [Running](running.md#http) describes, in the form that a public route
gets: Python FastMCP's rules, without the spec's extra check that an
`Origin` names the `Host`. On a loopback bind a page on another origin is
still refused, as it is for the endpoint. The extension asks for HTTPS in
production, which a proxy or your program provides; a card that `Run`
serves over TLS itself names `https`.

Never put credentials, internal addresses, or per-user data in a card.

## The JSON shape

The types `fastmcp.ServerCard`, `ServerCardRemote`, `ServerCardRepository`,
`ServerCardIcon`, `ServerCardInput`, and `ServerCardKeyValueInput` encode to
the JSON names below. They are fastmcp-go's own, in the shape of the
extension's `schema.ts`, and the shape the other fastmcp ports use.
`ServerCard.Validate` checks the constraints of its `schema.json`, and the
tests run the extension's valid and invalid examples through it.

| Field | Type | Rule |
| --- | --- | --- |
| `$schema` | string | Required. Exactly `https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json`, `fastmcp.ServerCardSchemaURL`. |
| `name` | string | Required. 3 to 200 characters, `<namespace>/<name>` with one slash: namespace characters `[a-zA-Z0-9.-]`, name characters `[a-zA-Z0-9._-]`. |
| `version` | string | Required. At most 255 characters, and not a range such as `^1.2.3`, `>=1.0`, `1.x`, or `1.*`. |
| `description` | string | Required. 1 to 100 characters. |
| `title` | string | At most 100 characters. |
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
`default`, `placeholder`, `value`, and `choices`. Empty optional fields are
left out of the JSON, not written as `null`, so `isRequired` and
`isSecret` appear only when they are true.

A client compares the card with `server/discover` once it connects and
trusts the live values where they differ; the card is advice for choosing
and configuring a connection, not a security boundary.
