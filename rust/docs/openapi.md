# OpenAPI

The `fastmcp-sdk-openapi` package exposes operations from an OpenAPI 3.0 or
3.1 document as tools, resources and resource templates. Add this package
from the same Git revision as `fastmcp-sdk` and import it as `fastmcp_openapi`.
You can serve an API without linking its web framework into the MCP server.

## Serve a document

Save the JSON document emitted by utoipa, aide or poem-openapi as
`openapi.json`. Read the file into a `serde_json::Value`, or pass a
serializable in-memory specification through `serde_json::to_value`.
Supply the API base URL, including any path prefix, separately.

```rust,no_run
use fastmcp_openapi::{OpenApi, from_openapi};
use std::{error::Error, fs};

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let spec = serde_json::from_slice(&fs::read("openapi.json")?)?;
    let options = OpenApi::new("https://api.example.com/v1");
    let server = from_openapi(spec, options)?;
    server.run().await?;
    Ok(())
}
```

`from_openapi` names the server after `info.title` and uses
`DereferenceRefsMiddleware` to inline local schema references in tool lists.
To combine the operations with other components, add `options.provider(spec)?`
to an existing server with `add_provider`.

## Choose what clients see

Each operation becomes a tool by default. The first matching `RouteMap`
wins. A rule can require any of several HTTP methods, a regular expression
matching the path template and all of a set of tags. Put exclusions first
and use an unconditional exclusion last to expose only selected operations.

```rust
use fastmcp::client::Client;
use fastmcp_openapi::{Kind, OpenApi, RouteMap, from_openapi};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let spec = json!({
        "openapi": "3.1.0",
        "info": {"title": "Store", "version": "1"},
        "paths": {
            "/items/{id}": {
                "parameters": [{
                    "name": "id", "in": "path", "required": true,
                    "schema": {"type": "integer"}
                }],
                "get": {
                    "operationId": "read_item", "tags": ["catalog"],
                    "responses": {"200": {"description": "Item"}}
                },
                "delete": {"responses": {"204": {"description": "Deleted"}}}
            }
        }
    });
    let options = OpenApi::new("https://api.example.com/v1")
        .route(RouteMap::new(Kind::Template).method("GET").require_tag("catalog"))
        .route(RouteMap::new(Kind::Exclude))
        .name("read_item", "item")
        .tag("store");
    let server = from_openapi(spec, options)?;
    let client = Client::connect(&server).await?;
    let templates = client.list_resource_templates().await?;
    assert_eq!(templates[0].uri_template, "resource://item/{id}");
    assert!(client.list_tools().await?.is_empty());
    client.close().await?;
    Ok(())
}
```

Use `Kind::Resource` for a fixed URI and `Kind::Template` for a URI with
one segment per path parameter, ordered by parameter name. Use tools for
operations that need query values or a request body. `map_route` can change
the kind selected by a rule. `customize` can edit each generated definition,
including a tool's annotations, before registration.

Names come from the operation ID up to the first `__`, the summary, or
the method and path. `name` overrides an operation ID. The provider
normalizes names, limits them to 56 characters before adding a suffix and
numbers duplicates within each kind. The operation's tags, the rule's
tags and the provider's tags appear together in `_meta.fastmcp.tags`.

## Requests and responses

Path-level parameters apply unless an operation overrides the same name
and location. The provider handles simple, label and matrix path parameters,
form, space-delimited, pipe-delimited and deep object queries, headers and
cookies. Object body properties become arguments. A colliding parameter
gets a suffix such as `id__path`. An array or scalar body uses one argument,
usually `body`. JSON, form, multipart fields and raw text are supported.
When a body declares several media types the provider uses the first schema
in the JSON map's iteration order. The workspace uses sorted JSON keys.

Tools return JSON as structured content, wrapping arrays and scalars under
`result`. Other responses become text. A successful response with no body
such as HTTP 204 suppresses the advertised output schema.
`without_output_validation` advertises a permissive object schema.
Resources return JSON, text or XML as text and binary data as a blob.

## Upstream configuration

Use a trusted document. The base URL stays fixed even when the document
specifies servers. The provider never fetches external references or
follows redirects. Configure a `reqwest::ClientBuilder` through `client`
for upstream credentials or transport settings. By default, the provider
forwards the filtered headers from `Context::http_headers`, omits
`Accept-Encoding` and `Mcp-*` headers and keeps explicit operation headers.
Use `forwarded_headers(&["x-request-id"])` to narrow that list or
`forwarded_headers(&[])` to disable forwarding.

The default timeout covers sending the request and reading the response
for up to 30 seconds. The response limit is 1 MiB. Change them with
`timeout` and `max_response_size`. Timeouts and rate limits give retry
guidance. Other HTTP failures include the status and up to 1,000 characters
of non-HTML error text. Set `mask_error_details(true)` on the server to
hide upstream details.
