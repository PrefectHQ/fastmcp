# Component versions

Use `fastmcp::versions` to compare component versions and combine a caller's
requested version with a provider's supported range. A tool, prompt, resource
or resource template can have several versions. Each has its own handler,
schema and access checks.

## Register versions

Give each version the same tool or prompt name, or the same resource URI.
Use `version = "..."` with any of the three macros, or `.version("...")` on a
`Tool`, `Prompt` or `Resource`.

```rust
use fastmcp::{FastMCP, client::Client, tool, tools};
use serde_json::json;

#[tool(name = "greet", version = "1.9")]
fn old() -> &'static str { "hi" }

#[tool(name = "greet", version = "1.10")]
fn current() -> &'static str { "hello" }

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let server = FastMCP::new("Greetings").tools(tools![old, current]);
    let client = Client::connect(&server).await?;
    let listed = client.list_tools().await?;
    assert_eq!(listed.len(), 1);
    assert_eq!(json!(listed[0].meta)["fastmcp"]["versions"], json!(["1.10", "1.9"]));
    assert!(server.handle().remove_tool_version("greet", "1.10"));
    let result = client.call_tool_raw("greet", json!({})).await?;
    assert_eq!(result.content[0].as_text().unwrap().text, "hi");
    client.close().await?;
    Ok(())
}
```

Use a nonempty version without `@`. A name or URI can hold either one
unversioned component or versioned components. Registering the same version
spelling twice follows `OnDuplicate`. `remove_tool_version`,
`remove_prompt_version` and `remove_resource_version` take an exact spelling.
`remove_tool`, `remove_prompt` and `remove_resource` remove every version.

## Request a version

Lists include one entry per name or URI. Its `_meta.fastmcp.version` is the
newest version the caller can use. Its `_meta.fastmcp.versions` contains every
version that caller can use, newest first.

A call, get or read selects the same version by default. Send
`"_meta": {"fastmcp": {"version": "1.9"}}` in the request parameters to
choose a version. As in Go, a client can also send a range object such as
`{"gte": "1", "lt": "2"}` in place of the version string. Python FastMCP
4.2.8 reads string pins on the wire. If the newest match for an explicit
request is denied, the server answers as it would for an unknown component.

A task keeps the exact spelling selected at submission. The worker checks
that version on every round, and polling checks the current caller's access
to that version before returning the result.

A custom provider can list a definition per version with
`_meta.fastmcp.version` set. The server groups the definitions by name
or URI within that provider. Use the provider's default `get_tool`,
`get_prompt`, `get_resource` or `get_resource_template` in your handler to
select the same version. The first provider to supply a name still owns it.

## Limit registered versions

A server filter restricts its own registrations. Multiple filters all apply.
Use `ServerHandle::add_version_filter` to update a running server. The filter
keeps unversioned components by default.

```rust
use fastmcp::{FastMCP, versions::{VersionFilter, VersionSpec}};

let range = VersionSpec::default().gte("1").lt("2");
let server = FastMCP::new("Greetings")
    .version_filter(VersionFilter::new(range).exclude_unversioned());
```

A [visibility rule](visibility.md) can narrow a version range to individual
components. `Match::version` skips unversioned registrations. The server
applies these rules before choosing a version and assembling each
component's `_meta.fastmcp.versions`.

## Match a version

`VersionSpec::default()` accepts every version. Add an inclusive lower bound
with `gte` or an exclusive upper bound with `lt`. An exact request takes
precedence over both bounds on the same spec. To apply both a request and
a separate constraint, intersect them.

```rust
use fastmcp::versions::VersionSpec;

let supported = VersionSpec::default().gte("1").lt("2");
let request = VersionSpec::exact("v1.0");
let allowed = supported.intersect(&request);

assert!(allowed.matches(Some("1")));
assert!(!allowed.matches(Some("1.1")));
assert!(!supported.matches(Some("2")));
```

Pass `None` for a component that has no version. As in Python FastMCP,
`matches(None)` is true even when the ranges have no versions in common.
Use `matches_versioned` for a rule that should skip unversioned components.

## Select the newest version

Unversioned components sort first, then PEP 440 versions, then arbitrary
labels in case-sensitive text order. A label such as `latest` sorts above
every numeric version. Numeric parts compare by value, so `1.10` follows
`1.9`. Leading lowercase `v` prefixes and trailing zero release numbers
do not affect equality for PEP 440 versions.

Use `compare_versions` for equality and range checks. Use
`version_sort_key` to pick one spelling reproducibly when versions compare
equal. It breaks ties with the original text.

```rust
use fastmcp::versions::{compare_versions, version_sort_key};

assert!(compare_versions(Some("1.0"), Some("1")).is_eq());
let available = [None, Some("1.0"), Some("1")];
let newest = available.into_iter().max_by_key(|v| version_sort_key(*v));
assert_eq!(newest, Some(Some("1.0")));
```
