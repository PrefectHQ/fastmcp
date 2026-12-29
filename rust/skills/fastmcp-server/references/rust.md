# Rust: fastmcp-sdk

The package is `fastmcp-sdk` and its library is `fastmcp`, so code imports it
with `use fastmcp::...`. It is built on `rmcp`, the official MCP Rust SDK,
and needs tokio. Tool arguments and results are described with `serde` and
`schemars`, so a project that writes tools depends on both:

```toml
[dependencies]
fastmcp-sdk = { git = "https://github.com/PrefectHQ/fastmcp" }
schemars = "1"
serde = { version = "1", features = ["derive"] }
serde_json = "1"
tokio = { version = "1", features = ["macros", "rt-multi-thread"] }
```

## Version and docs

fastmcp-sdk is not on crates.io, so projects depend on the Git repository.
`cargo pkgid fastmcp-sdk` in the project prints the version and the commit
the lock file pins. The docs ship in the repository, so they match that
commit: `cargo metadata --format-version 1` gives the package's
`manifest_path`, which is `crates/fastmcp-sdk/Cargo.toml` inside the
checkout, and `docs/llms.txt` at the checkout's root lists every page. Read
only the pages the task needs. `cargo doc -p fastmcp-sdk --open` builds the
API reference.

## Schemas

`#[tool]` turns a function into a tool. The function's name is the tool's
name, its doc comment is the description, and each parameter's doc comment
describes that parameter. The input schema comes from the parameter types
through `schemars`: an `Option<T>` parameter is optional, an enum lists its
values, and `#[serde(default = "..")]` gives a default.
`#[schemars(extend("x-mcp-header" = "Region"))]` on a parameter makes the
HTTP transport require an `Mcp-Param-Region` header that matches the
argument; the parameter must be a string, integer, or boolean, not a
number. Register tools with
`tools![..]`:

```rust
use fastmcp::{FastMCP, Json, client::Client, tool, tools};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::json;

#[derive(Clone, Copy, Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
#[serde(rename_all = "lowercase")]
enum Unit {
    Mm,
    Cm,
    M,
    Km,
}

#[derive(Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
struct Length {
    value: f64,
    unit: Unit,
}

fn metres(unit: Unit) -> f64 {
    match unit {
        Unit::Mm => 0.001,
        Unit::Cm => 0.01,
        Unit::M => 1.0,
        Unit::Km => 1000.0,
    }
}

/// Convert a length from one metric unit to another.
#[tool(read_only)]
fn convert_length(
    /// The length to convert.
    value: f64,
    /// The unit of `value`.
    from: Unit,
    /// The unit to convert to.
    to: Unit,
) -> Json<Length> {
    Json(Length { value: value * metres(from) / metres(to), unit: to })
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Converter").tools(tools![convert_length]);
    let client = Client::connect(&mcp).await?;

    let listed = client.list_tools().await?;
    let result = client
        .call_tool("convert_length", json!({ "value": 2.5, "from": "km", "to": "m" }))
        .await?;

    assert_eq!(listed[0].name, "convert_length");
    assert_eq!(result.data::<Length>()?, Length { value: 2500.0, unit: Unit::M });
    client.close().await?;
    Ok(())
}
```

Wrap a struct or `Vec` in `Json<T>` to return it from a tool. The tool derives
an output schema from `T` and sends the value as text and `structuredContent`.
For non-object schemas, including arrays, numbers, booleans, `String` and
`&'static str`, the tool wraps structured content as `{"result": value}`.
Without a schema, as with `Json<serde_json::Value>`, only objects get
automatic structured content. Use `ToolResult` to set it explicitly.

An integer argument accepts whole floats such as `3.0` when they fit the
Rust type and lie strictly between −2⁶³ and 2⁶³. Fractions and numeric
strings are rejected.

Arguments are deserialized before the function runs, and a call with a
missing argument, an unknown enum value, or an argument the function does
not take fails without running it, with a message that names the
argument, such as `invalid arguments: "value" is required` or
`invalid arguments: "precision" is not in the schema`. The input schema
says `additionalProperties: false`, so clients can see that rule. A parameter of type `Context` or `State<T>` is filled in by the
server and left out of the schema; mark a parameter `#[arg]` when its own
type happens to be named `Context` or `State`. Arguments must be owned
types, and a function that does not consume one trips clippy's pedantic
`needless_pass_by_value`; silence it on the function with
`#[expect(clippy::needless_pass_by_value, reason = "...")]`.

A `Context` parameter gives the handler its request:
`ctx.info(message).await` and its siblings log to the client,
`ctx.log(LogLevel::Notice, message).await` logs at any level with
`fastmcp::LogLevel`, `ctx.report_progress(done, total, message).await` reports
progress, and `ctx.http_headers()` returns the HTTP request's headers, minus
credentials such as `authorization` and `cookie`, as a
`fastmcp::http::HeaderMap`, or `None` over stdio and in memory;
`ctx.all_http_headers()` keeps the credentials. `ctx.client_id()`,
`ctx.client_extension(id)`, `ctx.transport()`, and `ctx.meta()` read what the
client sent; `ctx.logger(name)`, `ctx.log_extra(level, msg, extra)`, and
`ctx.log_data(level, data)` send named and structured logs (`ctx.log` sends
Python's `{"msg", "extra"}` shape); `ctx.read_resource(uri).await`,
`ctx.get_prompt(name, args).await`, and `ctx.list_tools().await` call the
server's own components through its middleware; and `ctx.extract::<T>()`
makes any `FromContext` type. Read `docs/context.md`.

Components carry Python's metadata through builder methods and attribute
arguments: `icons = [Icon::new(url)]` on `#[tool]`, `#[resource]`, and
`#[prompt]`; `output_schema = json!({..})` and `Tool::annotations` on a
tool; `annotations`, `size`, and `cache(ttl, scope)` on a `Resource`; and
`meta` on a `Prompt`. `FastMCP` takes `title`, `description`,
`website_url`, and `icons`. `Resource::file(uri, path)` and
`Resource::directory(uri, path, DirectoryListing::new())` serve a file or a
directory listing from an absolute path, and `tools::feedback_tool(handler)`
is Python's `create_feedback_tool`. `Tool::app(AppConfig)` and
`Tool::visibility` set an MCP Apps tool's `_meta.ui`; read `docs/apps.md`.

The macros find the library through the `fastmcp-sdk` dependency in the
package's `Cargo.toml`, under whatever name it has there. A package that
reaches fastmcp through another crate that re-exports it names the path
with `crate`, as in `#[tool(crate = "my_sdk::fastmcp")]`; `#[resource]` and
`#[prompt]` take the same argument.

## Errors

Use `version = "2"` on `#[tool]`, `#[prompt]` or `#[resource]` to register
multiple versions under one name or URI. The server lists the newest
version each caller can use. See `docs/versions.md`.

For background tasks, add `fastmcp-sdk-tasks`, register
`.extension(fastmcp_tasks::TasksExtension::new())`, and mark the tool with
`#[tool(task)]`. To require task support, use
`#[tool(task = fastmcp::tools::TaskConfig::required())]`. See `docs/tasks.md`.

A tool that returns `Result<_, ToolError>` reports failure two ways.
`ToolError::new("...")` is a message written for the caller: the client gets
a result with `isError: true` and that text. Any other error converts into a
`ToolError` with `?` as an unexpected error, and with
`FastMCP::mask_error_details(true)` the client sees only `Error calling
tool 'name'`, as Python FastMCP sends, while the server logs the real error
with `tracing`. A panic in a handler is caught and reported with the same masked
message, on a `#[tool(blocking)]` thread too. A `ProtocolError`, such as
`ProtocolError::invalid_params(..)`, answers with a JSON-RPC error instead
of a result, and it converts with `?` or `ToolError::protocol`; masking
does not hide its code, message, or data. Use it only when the caller broke
the protocol contract.

```rust
use fastmcp::{FastMCP, ProtocolError, client::{Client, ClientError}, tool, tools, tools::ToolError};
use serde_json::json;

/// Read a number from text.
#[tool]
fn parse_count(text: String) -> Result<i64, ToolError> {
    if text.is_empty() {
        return Err(ToolError::new("text must not be empty"));
    }
    if text.len() > 20 {
        Err(ProtocolError::invalid_params("text is longer than 20 bytes"))?;
    }
    Ok(text.parse::<i64>()?)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Counter")
        .mask_error_details(true)
        .tools(tools![parse_count]);
    let client = Client::connect(&mcp).await?;

    let empty = client.call_tool("parse_count", json!({ "text": "" })).await;
    let invalid = client.call_tool("parse_count", json!({ "text": "ten" })).await;
    let long = client.call_tool("parse_count", json!({ "text": "1".repeat(21) })).await;
    let missing = client.call_tool("parse_count", json!({})).await;
    let unknown = client.call_tool("parse_count", json!({ "text": "1", "base": 10 })).await;

    assert!(matches!(empty, Err(ClientError::Tool(e)) if e.message() == "text must not be empty"));
    assert!(matches!(
        invalid,
        Err(ClientError::Tool(e)) if e.message() == "Error calling tool 'parse_count'"
    ));
    assert!(matches!(long, Err(ClientError::Protocol(e)) if e.code() == -32602));
    assert!(matches!(
        missing,
        Err(ClientError::Tool(e)) if e.message() == r#"invalid arguments: "text" is required"#
    ));
    assert!(matches!(
        unknown,
        Err(ClientError::Tool(e)) if e.message() == r#"invalid arguments: "base" is not in the schema"#
    ));
    client.close().await?;
    Ok(())
}
```

A resource handler returns `ResourceError::not_found(..)` for a URI that
matches its template but names nothing, and a prompt handler returns
`PromptError::new(..)`. A template value is checked after percent-decoding,
and the read fails with invalid-params when the value climbs out with
`..`, is an absolute path such as `/etc` or `C:\x`, holds a NUL byte, or,
for a `{name}` variable, holds a `/`. These are Python FastMCP's checks;
`#[resource(.., allow_traversal = ["var"])]` exempts a variable that
legitimately holds such text. Read `docs/resources.md`.

## Protocol

fastmcp-sdk serves and speaks only MCP 2026-07-28, statelessly: there is no
`initialize` handshake and no transport session. An older client that sends
`initialize` gets JSON-RPC error `-32022` naming the supported version.
`Client::connect` returns `ClientError::UnsupportedProtocol` for a server
that does not speak 2026-07-28.

Ask the user for input with `ctx.elicit::<T>(key, message)?`. The first call
ends the round with an input-required result; the client answers and calls
the tool again, and the handler runs from the top, so code before `elicit`
runs once per round. `T` is a struct whose fields are strings, numbers,
booleans, enums of strings, or `Vec`s of enums of strings (a multi-select),
and an enum needs no `#[schemars(inline)]`; a type with any other field,
a `format` other than `email`, `uri`, `date`, or `date-time`, or a minimum
above a maximum fails the call with an error that names the type and the
field. `#[schemars(title = "..")]` on each enum variant makes a titled
choice, and `length`, `range`, and `email` set limits and formats. The
server checks the answer against the form before the handler sees it.
`ctx.elicit_value::<V>` asks for one value, `ctx.elicit_choice` and
`ctx.elicit_choices` take a `Choice` list built at run time, and
`ctx.elicit_url(key, message, url)` sends the user to a web page. Tools,
resources, and prompts can all ask. For a sampling or roots request, return
`ToolError::input_required(InputRequired::new(..))` and read the answer on
the next round with `ctx.input_response::<R>(key)`.
`ctx.set_request_state(&value)` carries values to the
next round, signed but not encrypted, and bound to the call and to the
access token's caller. A
client that did not declare the elicitation capability, or that declared only
`url` mode when the form needs `form` (an empty `elicitation` object means
form mode), gets JSON-RPC error `-32021` with the missing capability in
`requiredCapabilities` instead of a question, so a tool that can do without
the answer checks `ctx.client_capabilities().elicitation` first. Give every replica the same
key of at least 32 bytes in `FASTMCP_REQUEST_STATE_KEY`, or with
`FastMCP::request_state_key`. Read `docs/protocol.md` and
`docs/elicitation.md`.

## Testing

`Client::connect(&mcp)` connects a real client to a server in memory, with
no subprocess or port. Build the server in a `server()` function that both
`main` and the tests call, and check results the way a client sees them:

```rust
use fastmcp::{FastMCP, Json, client::{Client, ClientError}, tool, tools, tools::ToolError};
use serde_json::json;

/// Search the notes for a query.
#[tool(read_only)]
fn search_notes(query: String) -> Result<Json<Vec<String>>, ToolError> {
    if query.is_empty() {
        return Err(ToolError::new("query must not be empty"));
    }
    Ok(Json(vec![format!("a note about {query}")]))
}

fn server() -> FastMCP {
    FastMCP::new("Notes").tools(tools![search_notes])
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&server()).await?;

    let error = client
        .call_tool("search_notes", json!({ "query": "" }))
        .await
        .err();

    assert!(matches!(error, Some(ClientError::Tool(e)) if e.message() == "query must not be empty"));
    client.close().await?;
    Ok(())
}
```

In a test, the same body goes in a `#[tokio::test] async fn`. A
`tokio::process::Command` or `std::process::Command` target runs the server
as a subprocess over stdio, and an `http://` URL connects over Streamable
HTTP with the `http-client` feature. A request waits as long as the server
takes unless `Client::builder().timeout(limit)` sets a limit, past which it
fails with `ClientError::Timeout`, counting each round trip to the server and
not the time a handler takes to answer; `init_timeout(limit)` limits `connect`.
See `docs/testing.md` and `docs/client.md`.

## Client settings

`Client::builder()` takes the client's handlers and settings before
`connect`. `on_elicitation` (form requests), `on_url_elicitation`,
`on_sampling` (or `on_sampling_with_tools`), and `roots(..)` (each root a
`file://` URI) make the client declare the matching capability, so a
server asks for input only from a client that can answer.
`on_tool_list_changed`, `on_prompt_list_changed`, and
`on_resource_list_changed` take a callback with no arguments, and
`on_resource_updated` takes one for `Client::subscribe`. The handlers run
concurrently, so one that asks a single user must serialize itself. Over
HTTP, `bearer_token("..")` and `header(name, value)` go only to the
server's own origin, and `header` refuses `Accept`, `Content-Type`, and
every `Mcp-` header with `ClientError::Config`. The `client-auth` feature
adds `oauth(AuthorizationManager)` for rmcp's OAuth client, which follows
only same-origin redirects; fastmcp-sdk runs no OAuth
flow. `client.peer()` returns rmcp's `Peer` for anything else, and
`ClientBuilder::extension` declares a `ClientExtension`. Read
`docs/client.md`.

## Completion

`Prompt::complete(argument, completer)` and
`Resource::complete(variable, completer)` suggest values while a user types,
and `FastMCP::completion(completer)` answers for everything else, as
Python's `@mcp.completion` does. A completer is an async function of
`(Context, CompletionRequest)` that returns a `Vec` of strings or a
`Completion`, filtered by `request.value`, with at most 100 values. The
server declares the `completions` capability once something completes, and
a reference that names no prompt or template is invalid
params. Read `docs/completion.md`.

## Skills

Build a skill with `Skill::new(name, description, instructions)` and
`.file(path, bytes)`, or read one with `Skill::from_directory`, whose
directory name must match the `name` in its `SKILL.md`; `write_dir` writes
one to a new directory named for it. Serve it with
`FastMCP::skill`. `skills/list` returns skills sorted by the URI of their
`SKILL.md`, as Python FastMCP does. The client reads a skill back with
`list_skills` and `read_skill`, which checks each file's size and digest:

```rust
use fastmcp::{FastMCP, client::Client, skills::Skill};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let triage = Skill::new(
        "issue-triage",
        "Assign an incoming bug report to the team that owns it.",
        "Check for duplicates. For a new issue, choose an owner from routing.md.\n",
    )?
    .file("routing.md", "Login failures go to Identity.\n")?;
    let client = Client::connect(&FastMCP::new("Triage").skill(triage.clone())).await?;

    let listed = client.list_skills().await?;
    let read = client.read_skill(&listed[0].uri).await?;

    assert_eq!(listed[0].uri, "skill://issue-triage/SKILL.md");
    assert_eq!(read, triage);
    client.close().await?;
    Ok(())
}
```

To serve skills from disk, add a `SkillsDirectoryProvider` with
`FastMCP::skill_source`. It serves every folder below its roots that holds a
`SKILL.md`, at its path under the root, and `reload_on_request()` follows
edits. `fastmcp::skills::vendor::claude()` and the functions beside it serve
the directories of coding assistants. A `SkillCatalogProvider::new(loader)`
serves the skills an async loader returns, keyed by path, such as
`ops/deploy`. The skills extension also answers `resources/directory/read`.
The first skill at a path wins, files and all.

Read `docs/skills.md`.

## Events

Add `fastmcp-sdk-events` from the same revision. Create a
`fastmcp_events::EventsExtension`, register `event::<T>(name)` with an
object payload and pass the extension to `FastMCP::extension`. Call
`emit` on the event handle. Use `filtered_event` to check the caller's
access for each event. Clients can poll or stream. For authenticated
webhook subscriptions, enable `Webhooks` on the extension builder.
Use the `redis` feature for shared history and configure a separate
shared store for webhook records. Read `docs/events.md`.

## Storage

`fastmcp::store::Store` is a key-value store of JSON objects in named
collections, with `get`, `put` with a `Ttl`, `delete`, which returns
`true` to at most one caller and only for a value that had not expired, and
`put_if_absent`, which stores a value only when no live one is there and
returns `true` to at most one caller. Use `put_if_present` to update a
live entry without recreating it after expiry or deletion.
`MemoryStore` keeps entries in the process. `FileStore` (crate
`fastmcp-sdk-store-file`) and `RedisStore` (`fastmcp-sdk-store-redis`) write
the files and Redis keys Python FastMCP's stores write, and
`EncryptedStore` (`fastmcp-sdk-store-encrypted`) wraps any store with
Python's Fernet envelope. `Collection<T>` stores one serde type, as
Python's `PydanticAdapter` does. A `Ttl::After` of zero is an error, and
there is no way to list keys. Give a store a `ManualClock` with
`with_clock` to expire entries in a test without waiting:

```rust
use std::time::{Duration, SystemTime};

use fastmcp::store::{ManualClock, MemoryStore, Store, Ttl};
use serde_json::Map;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let clock = ManualClock::new(SystemTime::now());
    let store = MemoryStore::new().with_clock(clock.clone());
    store.put("codes", "abc", Map::new(), Ttl::After(Duration::from_secs(300))).await?;
    assert!(store.delete("codes", "abc").await?);
    assert!(!store.delete("codes", "abc").await?);

    store.put("codes", "def", Map::new(), Ttl::After(Duration::from_secs(300))).await?;
    clock.advance(Duration::from_secs(300));
    assert_eq!(store.get("codes", "def").await?, None);
    Ok(())
}
```

Read `docs/storage.md`.

## Composition

`FastMCP::mount(&child, Some("ns"))` serves another server's components as
`ns_name` and `scheme://ns/rest`, with the child's middleware and masking
applied to each request that reaches it; `None` keeps their names.
`mount_with_tool_names` also renames the child's tools, as Python's
`tool_names` does, and a child's skills are served by the parent's skills
extension. The namespace prefixes every skill file URI. Each request
sees one catalog across all pages it fetches from a child.
When a change arrives over multiple mount paths, a listener
hears it once if any path makes the component visible.

A `Provider` (from `fastmcp::providers`) serves components from anywhere: add
it with `add_provider(provider, namespace)`, and return `Ok(None)` from a
call, read, or get it does not serve. The server's own components come
first, then providers in the order added. `on_duplicate(OnDuplicate::Error)`
refuses a second component with a taken name. Read `docs/composition.md`.

Enable `proxy` to serve another MCP server through `create_proxy(target)`.
A target can be a connected `Client`, a `std::process::Command` or, with
`http-client`, a URL. For a namespace, use `ProxyProvider::new(target)`
with `add_provider`. Register it with `skill_source` too to include skills.
Read `docs/proxy.md` for header forwarding and limits.

## Transforms

`FastMCP::add_transform(t)` changes what the server serves without changing
its registrations: `providers::Namespace::new("ns")` prefixes names and
URIs, `transforms::ToolTransform` renames tools and their arguments,
`PromptsAsTools` and `ResourcesAsTools` add tools that read prompts and
resources, and `RegexSearch` and `Bm25Search` list `search_tools` and
`call_tool` in place of the tools. Auth checks still hide a component under
every name a transform gives it. `transforms::Transformed::new(provider)`
gives one provider its own transforms. Read `docs/transforms.md`.

## Sessions

Use `ctx.user_session()?` for durable state per authenticated user. Add
`fastmcp::sessions::SessionProvider` to expose session creation and deletion.
Resolve a `SessionId` with `ctx.get_session(&id).await?`. Keep anonymous IDs
secret. Use `ctx.disable_components`, `ctx.enable_components` and
`ctx.reset_visibility` for one caller. Read `docs/sessions.md` for quotas,
expiry and shared stores.

## Visibility

Use `disable`, `enable`, and `enable_only` on `FastMCP` or its live handle
with a `fastmcp::visibility::Match` selector. Combine `names`, `keys`, `tags`,
`version` and `components` to narrow a rule. A disabled component behaves like an
unknown one. Local components list `_meta.fastmcp.tags` as `[]` by default.
When no explicit tags are set, visibility rules can match tags from `meta`.
Read `docs/visibility.md`.

## Running

`FastMCP::run` serves stdio, or Streamable HTTP when `FASTMCP_TRANSPORT=http`,
on `127.0.0.1:8000` at `/mcp` by default. Over stdio it returns `Ok(())`
when the client closes the input, even before any valid request. Over HTTP
it stops on Ctrl-C, or on SIGTERM on Unix: handlers of calls in flight see
`ctx.is_cancelled()` and `ctx.cancelled()`, each call still gets its
handler's result, and `run` returns once every call has it. `serve_http`
takes a bound listener and a shutdown future instead, and installs no
signal handler. Over stdio, standard output carries the protocol, so log
to standard error, with a `tracing` filter such as `info,rmcp=error`,
which keeps rmcp's per-request lines out. `http_service()` returns a tower service to mount in an existing
axum or hyper server. On a loopback bind the server checks `Host` and
`Origin` against DNS rebinding as Python FastMCP does. Read
`docs/running.md`.

Change a server that is serving through `mcp.handle()`: `add_tool`,
`add_resource`, and `add_prompt` return `Result`, and `remove_tool(name)`,
`remove_resource(uri)`, and `remove_prompt(name)` return whether they
removed one. `remove_resource` never removes a skill's files. Each change
sends `notifications/*/list_changed` to clients that opened a
`subscriptions/listen` stream (clients that set `on_tool_list_changed` and
the like). When something the registry cannot see changes, call
`notify_tools_changed`, `notify_prompts_changed`,
`notify_resources_changed`, or `notify_resource_updated(uri)`; the last
reaches clients that called `Client::subscribe(uri)`. A skill that changes
on disk sends nothing unless you call `notify_resources_changed`.

`FastMCP::route(Route::new("/health", axum::routing::get(handler)))` adds a
route beside the endpoint, as Python's `custom_route` does. It needs no
bearer token and gets the Host and Origin checks; `Route::public` lets
pages on other origins read it. An application that mounts the service
merges `custom_routes(&config)`. `HttpConfig::max_request_body_bytes`
changes the 4 MiB body limit, `HttpConfig::shutdown_timeout` the 30 seconds
that shutdown waits for requests in flight, and `FASTMCP_MASK_ERROR_DETAILS`
sets `mask_error_details` for a new server. `server_card(ServerCardConfig::new(
"com.example/weather", "Forecasts."))` publishes a Server Card at
`<endpoint>/server-card`, with CORS and an `ETag`, built from the live
`server/discover` values. Read `docs/server-cards.md`.

For OpenTelemetry, add `fastmcp-sdk-otel`: register
`fastmcp_otel::Telemetry::from_env()?` with `FastMCP::telemetry(..)` and
`Client::builder().telemetry(..)`, and install its `layer(tracer)` in the
`tracing` subscriber. Each request gets a span with Python FastMCP's name
and attributes, as `tools/call forecast`, and the client sends its trace
context in `_meta`. Each page of `skills/list` and each `skills/get` also
sends its client span's trace context. `FASTMCP_TELEMETRY_MODE` is `native`,
`propagation_only`, or `off`. A mounted component runs in a
`delegate <name>` span. Each server masks its own spans, so enable masking
on every server whose errors should stay private. For Python's usage metric, pass
`fastmcp_otel::UsageRecorder::new(&meter_provider)` to
`UsageMiddleware::new`. Read `docs/telemetry.md`.

## Built-in middleware

Register `ResponseCachingMiddleware` last. Use `included_tools` to cache
only repeatable tool calls and `partition` for request inputs such as tenant
headers. Set `ttl(CacheMethod::CallTool, Duration::ZERO)` to skip all calls.

The ports of Python's `fastmcp.server.middleware` are in
`fastmcp::middleware`: `LoggingMiddleware`, `StructuredLoggingMiddleware`,
`TimingMiddleware`, `DetailedTimingMiddleware`, `ErrorHandlingMiddleware`,
`RetryMiddleware`, `ResponseLimitingMiddleware`, `ToolTimeoutMiddleware`,
`ToolInjectionMiddleware`, `UsageMiddleware`, `DereferenceRefsMiddleware`,
and, with the `rate-limit` feature, `RateLimitingMiddleware` and
`SlidingWindowRateLimitingMiddleware`. Each is a builder added with
`FastMCP::middleware`; the first added runs outermost. They log through
`tracing`, follow `mask_error_details` when they write an error's text, and
`Tool::timeout(duration)` ends one tool's call at a deadline with a tool
error; a `#[tool(blocking)]` function keeps running, with `ctx.is_cancelled()`
true, and no retry starts while it does. `RetryMiddleware` retries a tool call
by default only for an `idempotent` or `read_only` tool.
`ServerHandle::get_tool` and HTTP header validation use the injected
definition when `ToolInjectionMiddleware` replaces a tool. Key a rate limit by
the token's `subject`, not its `client_id`. Read `docs/builtin-middleware.md`.

```rust
use fastmcp::{
    FastMCP,
    client::Client,
    middleware::{ErrorHandlingMiddleware, LoggingMiddleware, RetryMiddleware},
};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("service")
        .middleware(LoggingMiddleware::new())
        .middleware(ErrorHandlingMiddleware::new())
        .middleware(RetryMiddleware::new().max_retries(2));
    let client = Client::connect(&mcp).await?;

    client.list_tools().await?;
    client.close().await?;
    Ok(())
}
```

`mcp.manifest().await` returns a `Manifest`, the content of Python's
`fastmcp inspect --format fastmcp` for the same server: identity, tools,
prompts, resources, templates, tags, icons, annotations, and `_meta`, as a
caller with no token sees them through the middleware. `to_json()` prints it
indented by two spaces. Read `docs/manifest.md`.

## Authentication

Over HTTP, `FastMCP::auth(provider)` requires a bearer token on every
request; over stdio and in memory nothing changes. The providers live in
the `fastmcp-sdk-auth` package, whose library is `fastmcp_auth`, from the
same Git repository: `JwtVerifier` for JWTs from a key set URL, a PEM key,
or a shared secret; `IntrospectionTokenVerifier` for opaque tokens;
`RemoteAuthProvider`, which wraps a verifier and serves the protected
resource metadata at `/.well-known/oauth-protected-resource/<path>`;
`MultiAuth` for several sources; and `StaticTokenVerifier` and
`DebugTokenVerifier` for development. Give a `JwtVerifier` an `audience`:
without one it accepts tokens issued for any service, which the MCP spec
forbids, and logs a warning. A handler reads the verified token with
`ctx.access_token()`. Test with the `testing` feature's `FakeIdp`, which
serves keys and introspection on a loopback port. Read `docs/auth.md`.

Auth checks decide what an authenticated caller may see and use.
`Tool::auth`, `Resource::auth`, and `Prompt::auth` (and `auth = ...` on the
attributes) take `fastmcp::auth::require_scopes([...])`,
`require_roles([...], |claims| claims.get("roles"))`,
`restrict_tag(tag, [...])`, or `AuthCheck::new(|ctx| ...)`; a caller that
fails them sees the server as if the component were not registered.
`.middleware(AuthMiddleware::new(checks))` applies checks to every
component and refuses with "insufficient scope (required: ...)" when only
scopes are missing. Over stdio every check passes; in memory there is no
token. Read `docs/auth-checks.md`.

For Auth0 MCP, AuthKit, Authplane, Descope, Keycloak, PropelAuth, Scalekit
and Supabase, use `fastmcp_auth_providers::RemoteProvider` from
`fastmcp-sdk-auth-providers`. Read `docs/remote-providers.md` for the issuer,
audience and scope settings. For a registered application with Auth0,
AWS Cognito or Oracle Cloud Infrastructure, call
`fastmcp_auth_providers::OidcProvider`'s `auth0`, `aws_cognito` or `oci`
constructor and then `.discover(client_id, base_url).await?` to configure
the OAuth proxy. For GitHub, Google, Discord, Hugging Face, Clerk or
WorkOS, start with `fastmcp_auth_providers::OAuthProfile` and call
`.proxy(client_id, Some(secret), base_url)?` before setting the store.

For Microsoft Entra ID or Azure AD B2C, use
`fastmcp_auth_providers::AzureProvider`. Pass short API scopes. A multi-tenant
authority requires `allowed_tenants` or an exact `token_issuer`. See
`docs/remote-providers.md` for verification and delegated API calls.

A server that issues its own tokens uses the `fastmcp-sdk-oauth` package,
whose library is `fastmcp_oauth`: `AuthorizationServer::builder(provider,
base_url)` serves the OAuth 2.1 endpoints (metadata, `/authorize`,
`/token`, and with options `/register` and `/revoke`) and verifies the
tokens it issued, over an `OAuthProvider` that stores clients, codes, and
tokens. `InMemoryOAuthProvider` approves every request at once, for tests.
A provider's code exchange must remove the code atomically and refuse the
second caller. Read `docs/authorization-server.md`.

For a provider without dynamic client registration, such as GitHub or
Google, use `OAuthProxy::builder(authorize_url, token_url, client_id,
verifier, base_url)`, or `OidcProxyBuilder::new(config_url, client_id,
base_url).discover().await?` for an OIDC provider. It needs a `store`.
`Consent::Required` shows its consent page by default, and
`Consent::Remember` can reuse a browser's decision for the same client,
redirect URI, and scopes. Set `consent_page(ConsentPage::new())` to name
the server and set the page policy. With `Consent::External` or
`Consent::Disabled`, set `allowed_client_redirect_uris` such as
`["http://localhost:*"]`; `build` refuses otherwise. An unchecked
`/authorize` error never redirects, and userinfo in a redirect URI is
refused. Register `<base_url>/auth/callback` with the provider's app.
`identity_assertion(IdentityAssertion::new(issuers))` accepts SEP-990
identity assertions with replay protection. Customize per provider with
`ProxyHooks`. Read `docs/oauth-proxy.md`.
