---
title: Manifest
description: Describe a server as JSON, in the shape of Python FastMCP's `fastmcp inspect --format fastmcp`, to review what it offers or to compare it with another server.
---

`FastMCP::manifest` returns a description of the server in the shape of the
output of Python FastMCP's `fastmcp inspect --format fastmcp`: the server's
name, instructions, version, website, and icons, then every tool, prompt,
resource, and resource template with its tags, icons, annotations, `_meta`,
and schemas. Use it to review what a server offers, to diff one release
against another, or to compare a server with its Python twin.

```rust
use fastmcp::{Context, FastMCP, tools::Tool};
use schemars::JsonSchema;
use serde::Deserialize;

#[derive(Deserialize, JsonSchema)]
struct Ship {
    order: String,
}

#[tokio::main]
async fn main() {
    let mcp = FastMCP::new("orders").version("1.4.0").tool(
        Tool::new("ship", |_: Context, _: Ship| async {})
            .tags(["fulfilment"])
            .read_only(false),
    );

    let manifest = mcp.manifest().await.unwrap();

    assert_eq!(manifest.server.version.as_deref(), Some("1.4.0"));
    assert_eq!(manifest.tools[0].key, "tool:ship@");
    assert_eq!(manifest.tools[0].tags, Some(vec!["fulfilment".to_owned()]));
    assert_eq!(manifest.tools[0].annotations.as_ref().unwrap().read_only_hint, Some(false));
    println!("{}", manifest.to_json().unwrap());
}
```

`Manifest::to_json` returns the JSON indented by two spaces, as Python
prints it, and `to_value` returns it as a `serde_json::Value`; both return
a `serde_json::Result`, which is `Ok` for every manifest `manifest` makes. A manifest
that Python printed reads back into a `Manifest` with `serde_json`.

## What the manifest lists

The manifest lists components as a caller with no token sees them, as
Python's does. Each list runs through the server's middleware, so middleware
can add components or remove them, mounted servers and providers are
included, and a component that an auth check refuses to an anonymous caller
is left out. Skills appear as the resources that serve them, with their
files and their `_manifest`.

`manifest` does not start the server's lifespan and does not count as
serving, so it can run before the server is complete. A provider that can
list its components only after the lifespan started contributes none.

A tag appears in `tags` and not in `meta`. A component that a mounted
server or provider lists is the exception, as it is in Python: its `meta`
has a `fastmcp.tags` entry, empty when it has no tags. `mount` does this
for the components it lists. A provider of your own that lists a child's
components calls `mark_mounted(ctx, &mut meta)` on each
component's `_meta`. It marks only while the manifest lists components,
which `ctx.get::<ManifestListing>()` reports, and leaves the `_meta` of
any other request alone.

## Differences from Python's output

The output is equal to Python's for the same server, except for these:

- `environment.fastmcp` is this crate's version and `environment.mcp` is
  rmcp's.
- A resource template's `parameters` schema has one required string
  property for each variable in its URI, because the template does not keep
  a schema for them. Python's has the types of the handler's parameters.
- Tags are in the order they were given. Python lists them from a set, in
  no fixed order.
- `server.capabilities` is the value Python reports for every server, not
  what this server advertises.
- `server.version` is the version set with `FastMCP::version`, and `null`
  when none is set, though the server then tells clients this crate's
  version.

`manifest` returns a `ManifestError` when a middleware or provider fails a
list request.
