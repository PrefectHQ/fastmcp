---
title: Resources
description: Serve content that clients read by URI, from fixed resources and URI templates.
---

A resource is content that a client reads by URI: a configuration file, a
user's profile, a page of documentation. The client decides when to read it,
usually to put it in the model's context, and the server runs the Rust
function behind the URI and returns the contents. Use a resource for data
that a client fetches. For an operation the model decides to run, use a
[tool](tools.md).

A resource has a fixed URI such as `config://app`. A resource template has
variables, such as `users://{id}/profile`, and serves every URI that
matches.

## Fixed resources

`#[resource("uri")]` turns a function into a resource, and `resources![..]`
collects resources for `FastMCP::resources`. The function's doc comment is
the description clients list, and its name is the resource's name.

```rust
use fastmcp::{FastMCP, Json, client::Client, resource, resources};
use serde_json::{Value, json};

/// The service configuration.
#[resource("config://app")]
fn config() -> Json<Value> {
    Json(json!({ "region": "eu", "replicas": 3 }))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Config").resources(resources![config]);
    let client = Client::connect(&mcp).await?;

    let result = client.read_resource("config://app").await?;
    assert_eq!(
        serde_json::to_value(&result.contents)?,
        json!([{
            "uri": "config://app",
            "mimeType": "application/json",
            "text": r#"{"region":"eu","replicas":3}"#
        }])
    );
    client.close().await?;
    Ok(())
}
```

Like `#[tool]`, `#[resource]` keeps the function callable and adds a hidden
struct of the same name, so the same rules about name collisions and the
`dead_code` warning apply ([Tools](tools.md#registering-a-tool) explains
them).

## Return values

The return type decides the contents and their default MIME type:

| Return type | Contents | Default MIME type |
| --- | --- | --- |
| `String` or `&'static str` | text | `text/plain` |
| `Vec<u8>` | a blob, sent base64-encoded | `application/octet-stream` |
| `Json<T>` | `T` serialized as JSON text | `application/json` |
| `ResourceResult` | the contents you build | per item, as below |

A function can also return a `Result` of one of these with an error type
that converts into `ResourceError`; [Errors](#errors) covers that.

`mime_type = "..."` in the attribute replaces the default. A `ui://` URI
defaults to `text/html;profile=mcp-app`, the MIME type of an
[MCP Apps](apps.md) page.

`ResourceResult` holds several items, each a `ResourceContent` built with
`ResourceContent::text` or `ResourceContent::blob`. An item without its own
MIME type takes the resource's, and failing that, the default for text or
bytes. Each item and the result can carry `_meta`.

```rust
use fastmcp::{
    FastMCP, client::Client, resource, resources,
    resources::{ResourceContent, ResourceResult},
};
use serde_json::json;

/// The home page and its logo.
#[resource("site://home", mime_type = "text/html")]
fn home() -> ResourceResult {
    ResourceResult::new([
        ResourceContent::text("<h1>Welcome</h1>"),
        ResourceContent::blob(vec![0x89, 0x50, 0x4e, 0x47]).mime_type("image/png"),
    ])
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Site").resources(resources![home])).await?;

    let result = client.read_resource("site://home").await?;
    assert_eq!(
        serde_json::to_value(&result.contents)?,
        json!([
            { "uri": "site://home", "mimeType": "text/html", "text": "<h1>Welcome</h1>" },
            { "uri": "site://home", "mimeType": "image/png", "blob": "iVBORw==" }
        ])
    );
    client.close().await?;
    Ok(())
}
```

## What clients list

`resources/list` returns each fixed resource with its URI, name, MIME type,
and the optional title, description, and tags. Arguments to
`#[resource(..)]` set them:

| Argument | Effect |
| --- | --- |
| `name = "..."` | The name, in place of the function's name. |
| `description = "..."` | The description, in place of the doc comment. |
| `title = "..."` | A human-readable title for clients to show. |
| `mime_type = "..."` | The MIME type, in place of the default for the return type. |
| `tags = ["a", "b"]` | Tags, sent in `_meta.fastmcp.tags`. |
| `allow_traversal = ["var"]` | Exempts template variables from the [traversal screen](#the-path-traversal-screen). |
| `icons = [...]` | Icons for clients to show beside the resource: any expression that `Resource::icons` takes. |
| `auth = ...` | Checks a request must pass to see or read the resource: any expression that `Resource::auth` takes. See [auth checks](auth-checks.md). |
| `complete(var = ...)` | A completer for each named template variable, passed to `Resource::complete`; see [completion](completion.md).  Naming a variable the URI template does not have is a compile error. |
| `crate = "..."` | The path to fastmcp, when your crate renames the dependency or reaches fastmcp through another crate that re-exports it. |

```rust
use fastmcp::{FastMCP, client::Client, resource, resources};
use serde_json::json;

/// Release notes for the current version.
#[resource("docs://changelog", name = "changelog", title = "Changelog", mime_type = "text/markdown", tags = ["docs"])]
fn release_notes() -> &'static str {
    "# 1.2.3\n\nFaster startup.\n"
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("Docs").resources(resources![release_notes])).await?;

    let listed = client.list_resources().await?;
    assert_eq!(
        serde_json::to_value(&listed)?,
        json!([{
            "uri": "docs://changelog",
            "name": "changelog",
            "title": "Changelog",
            "description": "Release notes for the current version.",
            "mimeType": "text/markdown",
            "_meta": { "fastmcp": { "tags": ["docs"] } }
        }])
    );
    client.close().await?;
    Ok(())
}
```

Templates are listed separately, by `resources/templates/list`, with the
template as you wrote it in `uriTemplate`.

Registering a second resource with the same URI replaces the first, and the
server logs a warning through `tracing`.

The builder methods `icons`, `annotations`, and `size` set the rest of what
clients list. `annotations` takes a `fastmcp::protocol::Annotations`, which
says who the resource is for, how important it is, and when it last
changed. `size` is the size of the contents in bytes, which a host can show
or use to estimate what a read costs; a template lists no size.

### Cache hints

`FastMCP::cache(ttl, scope)` lets clients keep every list and read for
`ttl`. `Resource::cache(ttl, scope)` sets the hint of one resource's reads
in its place, and a handler that returns a `ResourceResult` sets the hint
of one read with `ResourceResult::ttl` and `ResourceResult::cache_scope`.
Each field comes from the nearest of the three that sets it, so a handler
can shorten the TTL and keep the resource's scope. A TTL of zero marks a
read as stale at once.

```rust
use std::time::Duration;

use fastmcp::{
    Context, FastMCP, client::Client,
    protocol::CacheScope,
    resources::{Params, Resource, ResourceContent, ResourceResult},
};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let prices = Resource::new("prices://today", |_: Context, _: Params| async {
        ResourceResult::new([ResourceContent::text("AAPL 230.10")]).ttl(Duration::from_secs(5))
    })?
    .cache(Duration::from_secs(60), CacheScope::Private);
    let mcp = FastMCP::new("Market")
        .cache(Duration::from_secs(3600), CacheScope::Public)
        .resource(prices);
    let client = Client::connect(&mcp).await?;

    let read = client.read_resource("prices://today").await?;
    assert_eq!((read.ttl_ms, read.cache_scope), (Some(5_000), Some(CacheScope::Private)));
    client.close().await?;
    Ok(())
}
```

## Files and directories

`Resource::file(uri, path)` serves the file at `path`, read on every read,
and `Resource::directory(uri, path, listing)` serves the list of files in
a directory as JSON, `{"files": ["a.txt", "sub/b.txt"]}`, with each name
relative to the directory, `/` between its parts, and the names sorted.
They are the Python library's `FileResource` and `DirectoryResource`. The
path must be absolute, so that what it names does not depend on the
directory the server started in; a relative one is a
`FileResourceError::RelativePath`.

A file's MIME type is `text/plain`, or `text/html;profile=mcp-app` at a
`ui://` URI, until `mime_type` names another. A file with a text MIME type
is sent as text and any other as a blob. Text types are those that start
with `text/` and the JSON, XML, and JavaScript types, so a file served as
`application/json` arrives as JSON text, where the Python library sends it
as a blob. A file that cannot be read, or a text file that is not UTF-8,
fails the read with `Error reading file <path>`, and the server logs the
cause.

A `DirectoryListing` says which files to list: those directly in the
directory by default, those in subdirectories too with `recursive()`, and
those whose path matches a glob with `pattern(..)`. Patterns follow
Python 3.14's `Path.glob`. In a pattern, `*` matches any run of characters
but `/`, `?` one character, and `[a-c]` or `[!a]` one character of a set;
`docs/*.md` lists the Markdown files in `docs`. A `**` segment matches any
number of directories, so `**/*.md` lists the Markdown files at any depth
and `docs/**` every file below `docs`. A recursive listing matches a
pattern against the end of each path, as Python's `rglob` does, so `*.md`
also finds Markdown files at any depth.

A listing never follows a link to a directory, so it never leaves the
directory through a link: neither `recursive()`, nor `**`, nor a pattern
that names the link, such as `linked/*`, lists the files behind it. A link
to a file is listed. Python's `glob` differs in one case: it follows a link
that a pattern names, though not one that `**` reaches. A listing leaves out
a subdirectory it cannot read.

```rust
use fastmcp::{FastMCP, client::Client, resources::{DirectoryListing, Resource}};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let dir = std::env::temp_dir().join(format!("fastmcp-docs-{}", std::process::id()));
    std::fs::create_dir_all(dir.join("guides"))?;
    std::fs::write(dir.join("README.md"), "# Notes\n")?;
    std::fs::write(dir.join("guides/setup.md"), "Install it.\n")?;
    std::fs::write(dir.join("logo.png"), [0x89, 0x50])?;

    let mcp = FastMCP::new("Notes")
        .resource(Resource::file("notes://readme", dir.join("README.md"))?.mime_type("text/markdown"))
        .resource(Resource::directory(
            "notes://index",
            &dir,
            DirectoryListing::new().recursive().pattern("*.md"),
        )?);
    let client = Client::connect(&mcp).await?;

    let readme = client.read_resource("notes://readme").await?;
    assert_eq!(serde_json::to_value(&readme.contents)?[0]["text"], "# Notes\n");
    let index = client.read_resource("notes://index").await?;
    let text = serde_json::to_value(&index.contents)?[0]["text"].clone();
    let listing: serde_json::Value = serde_json::from_str(text.as_str().unwrap_or_default())?;
    assert_eq!(listing, json!({ "files": ["README.md", "guides/setup.md"] }));
    client.close().await?;
    std::fs::remove_dir_all(&dir)?;
    Ok(())
}
```

## Resource templates

A URI with variables in braces is a template. Each variable needs a function
parameter of the same name, and the attribute fails to compile when one is
missing or when a parameter matches no variable. A `-` in a variable's name
becomes `_` in the parameter's name, so `{git-ref}` binds `git_ref`. Two
variables that differ only by `-` and `_`, such as `{a-b}` and `{a_b}`, would
need the same parameter, so the attribute rejects them, and so it does a
variable that starts with a digit. Parameters are read from the URI by name,
so `#[serde]` and `#[schemars]` attributes, which only tools use, fail to
compile on a resource's parameters.

Two forms of variable are supported:

- `{name}` matches one path segment: any text up to the next `/`.
- `{name*}` matches the rest of the path, across `/`.

Query expressions such as `{?limit}` are not supported, and a template that
uses one fails to compile. A template may be at most 8192 bytes long.

Matching takes time linear in the URI's length: each template compiles to
a regular expression, run by the `regex` crate, which does not backtrack.
When a variable could take more or less of the URI, it takes as much as
lets the rest of the template match, so `x://{a}-{b}` reads `x://1-2-3` as
`a = "1-2"` and `b = "3"`.

Values are percent-decoded, then parsed into the parameter's type with
`FromStr`. A `String` takes the value as it is, and `u32` and other types
parse it. A value that does not parse is an invalid-params error naming the
variable, so a read of `users://abc/profile` fails before the function runs.

```rust
use fastmcp::{FastMCP, client::{Client, ClientError}, resource, resources};
use serde_json::json;

/// One user's profile.
#[resource("users://{id}/profile")]
fn user_profile(id: u32) -> String {
    format!("user {id}")
}

/// A file under the docs root.
#[resource("files://{path*}")]
fn file(path: String) -> String {
    format!("contents of {path}")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Users").resources(resources![user_profile, file]);
    let client = Client::connect(&mcp).await?;

    let templates = client.list_resource_templates().await?;
    let listed: Vec<&str> = templates.iter().map(|t| t.uri_template.as_str()).collect();
    assert_eq!(listed, ["files://{path*}", "users://{id}/profile"]);

    let result = client.read_resource("users://7/profile").await?;
    assert_eq!(serde_json::to_value(&result.contents)?[0]["text"], "user 7");

    let result = client.read_resource("files://guides/setup.md").await?;
    assert_eq!(
        serde_json::to_value(&result.contents)?[0]["text"],
        "contents of guides/setup.md"
    );

    let error = client.read_resource("users://abc/profile").await.unwrap_err();
    assert!(matches!(&error, ClientError::Protocol(e) if e.code() == -32602));
    client.close().await?;
    Ok(())
}
```

A read goes to the first resource that serves the URI: a fixed resource
with that exact URI, else the first template that matches it, in the order
they were registered. A URI that nothing serves is a resource-not-found
error, `unknown resource: <uri>`, with the URI in the error's `data` as
`{"uri": "<uri>"}`, as SEP-2164 asks.

Unless the template itself contains a `?` or `#`, a URI's query and
fragment are removed before matching, so `users://7/profile?fields=name`
reads the same resource as `users://7/profile`. The contents still carry the
URI as the client sent it.

### The path traversal screen

Template values often name files or keys under a root, and a value such as
`../../etc/passwd` would climb out of it. Before the function runs, each
value is checked after percent-decoding, and the read fails with an
invalid-params error when:

- the value has a `..` segment that climbs above where the value starts;
  `a/../b` stays inside and passes, and `../b` does not;
- the value is an absolute path: it starts with `/` or `\`, or with a
  drive letter and a colon, such as `C:\Windows` or `C:x`;
- the value contains a NUL byte, such as `%00`;
- a `{name}` value contains a `/`, which only a `{name*}` value may hold,
  such as `%2F` in `notes://a%2Fb`.

These are the checks Python FastMCP applies by default. Like Python's, the
drive check also rejects a value such as `x:y`. When a variable
legitimately holds such text, such as a Git ref, exempt it with
`allow_traversal`, which counts `-` and `_` in a name as the same. A name
that is not a variable of the template fails to compile with
`#[resource]`, and `Resource::allow_traversal` logs a warning for it
through `tracing`:

```rust
use fastmcp::{FastMCP, client::{Client, ClientError}, resource, resources};

/// A file in the docs tree.
#[resource("docs://{path*}")]
fn doc(path: String) -> String {
    format!("doc {path}")
}

/// A branch or tag of a repository.
#[resource("git://{repo}/{git-ref}", allow_traversal = ["git-ref"])]
fn git_ref(repo: String, git_ref: String) -> String {
    format!("{repo} at {git_ref}")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Files").resources(resources![doc, git_ref]);
    let client = Client::connect(&mcp).await?;

    let error = client.read_resource("docs://../secret").await.unwrap_err();
    assert!(matches!(&error, ClientError::Protocol(e) if e.code() == -32602));

    let result = client.read_resource("git://app/..%2Fmain").await?;
    assert_eq!(serde_json::to_value(&result.contents)?[0]["text"], "app at ../main");
    client.close().await?;
    Ok(())
}
```

The screen guards against the common mistake; a function that opens files
should still check the final path against its root.

## Context and state

A resource function can take `ctx: Context` or `ctx: &Context` and
`State<T>` parameters, as a tool can ([Tools](tools.md#context-and-state)).
A resource can ask the user for input with `ctx.elicit`, and `?` carries the
request out of the function as it does in a tool; see
[Elicitation](elicitation.md#asking-from-a-prompt-or-a-resource).

## Errors

A resource has no error result of its own, so a failed read is a JSON-RPC
error, which `Client::read_resource` returns as `ClientError::Protocol`.
`ResourceError` makes one whose message the client sees:

| Constructor | JSON-RPC error |
| --- | --- |
| `ResourceError::not_found(message)` | resource not found, -32602 |
| `ResourceError::invalid_params(message)` | invalid params, -32602 |
| `ResourceError::new(message)` | internal error, -32603 |
| `ResourceError::protocol(error)` | the `ProtocolError` you give |

A `ProtocolError` also converts with `?` or `.into()`, and the client
receives its code, message, and data even when the server masks error
details.

MCP 2026-07-28 sends resource-not-found with the invalid-params code,
-32602, so a client tells the two apart by the message.

Any other error type that implements `std::error::Error` converts into a
`ResourceError` with `?`, as an unexpected error, sent as an internal
error. With `mask_error_details(true)` on the server, the client sees
`Error reading resource 'uri'`, which names the URI the client read, in
place of its message, as Python FastMCP sends, and
the server logs the original through `tracing`.

```rust
use fastmcp::{FastMCP, client::{Client, ClientError}, resource, resources, resources::ResourceError};

/// One user's profile.
#[resource("users://{id}/profile")]
async fn user_profile(id: u32) -> Result<String, ResourceError> {
    if id == 0 {
        return Err(ResourceError::not_found("no user has id 0"));
    }
    let file = std::fs::read_to_string(format!("/nonexistent/users/{id}"))?;
    Ok(file)
}

async fn error_message(client: &Client, uri: &str) -> String {
    match client.read_resource(uri).await {
        Err(ClientError::Protocol(error)) => error.message().to_owned(),
        other => format!("unexpected: {other:?}"),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Users")
        .mask_error_details(true)
        .resources(resources![user_profile]);
    let client = Client::connect(&mcp).await?;

    let error = client.read_resource("users://0/profile").await.unwrap_err();
    assert!(
        matches!(&error, ClientError::Protocol(e) if e.code() == -32602 && e.message() == "no user has id 0")
    );
    assert_eq!(
        error_message(&client, "users://7/profile").await,
        "Error reading resource 'users://7/profile'"
    );
    client.close().await?;
    Ok(())
}
```

A function that panics does not stop the server; the client gets an
internal error with the masked message.

## Resources without macros

`Resource::new` builds a resource from a URI and a closure that takes the
`Context` and the template's `Params`. `params.get("id")` returns the decoded
text of a variable, and `params.parse::<u32>("id")` parses it, with the same
invalid-params error as the attribute. `Resource::new` returns a
`TemplateError` for a URI it cannot parse, such as one with `{?limit}`,
which `?` converts into `fastmcp::Error` in a function that builds the
server. Builder methods set `name`, `title`, `description`, `mime_type`,
`tags`, `meta`, `icons`, `annotations`, `size`, `cache`, `app` for an
[MCP Apps](apps.md) page, and `allow_traversal`. `meta` merges its keys into the
resource's `_meta`, as `Tool::meta` does, and tags are merged into the
`fastmcp` key beside anything else it holds. Resources and templates list
`_meta.fastmcp.tags` as `[]` when neither `tags` nor `meta` supplies tags.
Without `name`, the resource is named after its URI.

```rust
use fastmcp::{
    Context, FastMCP, client::Client,
    resources::{Params, Resource, ResourceError},
};
use serde_json::json;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let item = Resource::new("items://{id}", |_: Context, params: Params| async move {
        let id: u32 = params.parse("id")?;
        Ok::<_, ResourceError>(format!("item {id}"))
    })?
    .name("item")
    .description("One item.");
    let client = Client::connect(&FastMCP::new("Items").resource(item)).await?;

    let templates = client.list_resource_templates().await?;
    assert_eq!(
        serde_json::to_value(&templates)?,
        json!([{
            "uriTemplate": "items://{id}",
            "_meta": { "fastmcp": { "tags": [] } },
            "name": "item",
            "description": "One item.",
            "mimeType": "text/plain"
        }])
    );
    let result = client.read_resource("items://3").await?;
    assert_eq!(serde_json::to_value(&result.contents)?[0]["text"], "item 3");
    client.close().await?;
    Ok(())
}
```

`resources::of::<config>()` returns the `Resource` of a `#[resource]`
function, for builder calls such as `meta` that the attribute has no
argument for.
