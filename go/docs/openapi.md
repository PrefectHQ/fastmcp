---
title: OpenAPI
description: Serve an HTTP API as MCP tools, resources, and resource templates from its OpenAPI document.
---

# OpenAPI

Install the `github.com/prefectlabs/fastmcp-go/openapi` module. Pass
`openapi.New` your server name, the JSON bytes of an OpenAPI 3.0 or 3.1
document, and `openapi.WithBaseURL` with the API's base URL. A Go web
framework that publishes an OpenAPI document can supply the same JSON.
The provider resolves local references. Bundle external references into
the document before loading it.

For example, given a document in `petsDoc`:

```go
server, err := openapi.New("Pets", []byte(petsDoc), openapi.WithBaseURL("https://pets.example/api"))
if err != nil {
	panic(err)
}
fmt.Println(server.Name())
```

Every operation becomes a tool by default. The tool name comes from the
operation ID up to the first double underscore, the summary, or the HTTP
method and path, in that order. Use `WithNames` to supply names by
operation ID. To add operations to an existing server, call
`openapi.NewProvider` and pass the provider to `server.AddProvider`.

## Selecting operations

`WithRouteMaps` accepts rules in priority order. Each rule can match HTTP
methods, a path regular expression, and OpenAPI tags. Use `openapi.Exclude`
to hide an operation, `openapi.Resource` for a fixed URI, or
`openapi.ResourceTemplate` to give clients a URI with path variables.
`WithRouteMapFunc` can choose the component type programmatically.
`WithComponentFunc` lets you edit names, descriptions, annotations, and
tags before clients see them. If `Component.Tags` is empty, the provider
uses tags from `Component.Meta`. Untagged components list
`_meta.fastmcp.tags` as `[]`.

## Calling the API

The provider builds path, query, header, cookie, and request-body values
from each operation's parameters and schema. It returns JSON responses
as structured tool content. Arrays and scalars appear under `result`.
For an API whose responses vary from the documented schema,
`WithoutOutputValidation` advertises a permissive object schema.

`WithBaseURL` takes precedence over `WithServerURL`, which reads the
first server URL from a trusted document. The default client follows no
redirects. With a custom `WithHTTPClient`, the provider applies the
client's redirect policy within the origin. Each call has a 30-second
timeout and a 1 MiB response-body limit. Adjust these with `WithTimeout`
and `WithMaxResponseSize`.

The provider drops Authorization, Cookie, proxy credentials, connection
headers, Accept-Encoding, and MCP transport headers. The upstream HTTP
transport negotiates response compression. It forwards other eligible headers by
default. `WithForwardedHeaders`
takes an allowlist and `WithoutForwardedHeaders` disables forwarding.
For an authenticated upstream, configure the HTTP client's transport.
Failed calls and reads name the tool or resource. Upstream HTTP errors
may include the response body. Pass
`openapi.WithServerOptions(fastmcp.WithMaskErrorDetails())` to hide these
details. Timeouts and rate limits retain their retry messages.
