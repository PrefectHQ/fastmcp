---
title: Context
description: Log to the client, report progress, read the request's ID, _meta, and client, call the server's own components, share values within a request, and notice when the client cancels.
---

A handler sometimes needs more than its arguments. A long import should
tell the user how far it has got, a tool should log what it did where the
client can see it, and a slow call should stop when the client gives up on
it. In fastmcp-sdk, each of these is a method on `fastmcp::Context`.

A [tool](tools.md), [resource](resources.md), or [prompt](prompts.md)
receives a `Context` by taking a parameter of that type. The macros
recognize the type by its name, fill it in for every request, and leave it
out of the tool's input schema. Clones of a `Context` share the same
request.

| Method | What it does |
| --- | --- |
| `ctx.debug`, `ctx.info`, `ctx.warning`, `ctx.error`, `ctx.log` | Send a log message to the client. |
| `ctx.report_progress(progress, total, message)` | Send a progress notification. |
| `ctx.request_id()` | Returns the JSON-RPC ID of the request. |
| `ctx.protocol_version()` | Returns the protocol version of the request, which is always 2026-07-28 in 0.1.0. |
| `ctx.insert(value)` and `ctx.get::<T>()` | Keep a value for the rest of the request. |
| `ctx.state::<T>()` | Returns the server's state value of type `T`. |
| `ctx.is_cancelled()` and `ctx.cancelled()` | Tell the handler that the client cancelled the request. |
| `ctx.http_headers()` | Returns the HTTP headers of the request, without credentials, when it came over HTTP. |
| `ctx.all_http_headers()` | Returns every HTTP header of the request, credentials included. |
| `ctx.client_capabilities()` | Returns the capabilities the client declared with the request. [Elicitation](elicitation.md) uses them. |
| `ctx.elicit`, `ctx.set_request_state`, and `ctx.request_state` | Ask the user for input, and keep values between the rounds of that call. [Elicitation](elicitation.md) covers them. |
| `ctx.method()` and `ctx.kind()` | Return the request's method, such as `tools/call`, and its `RequestKind`. |
| `ctx.server()` | Returns the `ServerHandle` of the server answering the request. |
| `ctx.access_token()` | Returns the access token the request was authenticated with, when the server authenticates requests. |
| `ctx.snapshot()` | Captures the request, so that background work can restore it as a detached context. |
| `ctx.log_extra(level, message, extra)`, `ctx.log_data(level, data)`, and `ctx.logger(name)` | Send a message with extra data, send any data as it is, and log under a name that the client sees as the notification's `logger`. |
| `ctx.meta()`, `ctx.client_id()`, `ctx.client_extension(id)`, `ctx.client_supports_extension(id)` | Read the request's `_meta`, its `client_id` key, and the extensions the client declared. |
| `ctx.transport()` | Returns how the client connected, as a `TransportKind`. |
| `ctx.mask_error_details()` | Says whether the server hides the text of unexpected errors. |
| `ctx.list_tools()`, `list_resources()`, `list_resource_templates()`, `list_prompts()`, `read_resource(uri)`, `get_prompt(name, arguments)` | Call the server's own components, as a client would. |
| `ctx.extract::<T>()` | Makes a `T` that implements `FromContext` from the request. |

## Logging

`ctx.info` and its siblings send a `notifications/message` notification to
the client. The data is `{"msg": <message>, "extra": null}`, the shape that
Python FastMCP's `LogData` has, so a client written against Python reads
`data["msg"]`. Each method is `async`, so `.await` it:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools};
use serde_json::{Value, json};
use tokio::sync::mpsc;

/// Import contacts from another system.
#[tool]
async fn import_contacts(ctx: Context, source: String) -> String {
    ctx.info(format!("importing contacts from {source}")).await;
    "imported 3 contacts".to_owned()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("contacts").tools(tools![import_contacts]);
    let (tx, mut rx) = mpsc::unbounded_channel::<Value>();
    let client = Client::builder()
        .on_log(move |message| {
            let _ = tx.send(message.data);
        })
        .connect(&mcp)
        .await?;

    client.call_tool("import_contacts", json!({ "source": "crm" })).await?;

    assert_eq!(
        rx.recv().await,
        Some(json!({ "msg": "importing contacts from crm", "extra": null }))
    );
    client.close().await?;
    Ok(())
}
```

The client decides whether it wants log messages, and from which level, on
each request: it sets the `io.modelcontextprotocol/logLevel` key in the
request's `_meta`. A message below that level is dropped, and a client that
sends no level receives nothing. The fastmcp-sdk client asks for every level
when you give it a log handler with `Client::builder().on_log(..)`, and for
none otherwise. The client calls `on_log` and `on_progress` from a new task
for each notification, so a callback can run after the call that caused it
has returned, and two notifications can reach their callbacks in a
different order from the one the server sent them in. The server sends
them in order; rmcp's client hands each one to its own task. The examples
read them from a channel instead of checking right after the call, and the
progress example sorts what it receives.

`ctx.log(level, message)` sends a message at any of the protocol's eight
levels, including `notice`, `critical`, `alert`, and `emergency`, which have
no method of their own. The level is a `fastmcp::LogLevel`, such as
`LogLevel::Critical`; its variants are ordered from least to most severe.
MCP 2026-07-28 deprecates logging (SEP-2577) and rmcp marks its own
`fastmcp::protocol::LoggingLevel` as deprecated, so fastmcp has its own type
and server code gets no deprecation warning.

A message that cannot be sent, because the connection has closed, is
logged with `tracing` on the server and does not fail the handler. The
server's own messages, such as that one, go to whatever `tracing`
subscriber your program installs; fastmcp-sdk installs none.

## Progress

`ctx.report_progress(progress, total, message)` reports how far a long
operation has got. Pass the amount done, the total when you know it, and
a short message saying what the handler is doing now, or `None`:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools};
use serde_json::json;
use tokio::sync::mpsc;

async fn sync_page(_page: &str) {}

/// Sync contacts from every page of the address book.
#[tool]
async fn sync_contacts(ctx: Context) -> String {
    let pages = ["A-H", "I-P", "Q-Z"];
    for (done, page) in (1u32..).zip(pages) {
        sync_page(page).await;
        ctx.report_progress(f64::from(done), Some(3.0), Some(page)).await;
    }
    "synced".to_owned()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("contacts").tools(tools![sync_contacts]);
    let (tx, mut rx) = mpsc::unbounded_channel();
    let client = Client::builder()
        .on_progress(move |p| {
            let _ = tx.send((p.progress, p.total, p.message));
        })
        .connect(&mcp)
        .await?;

    client.call_tool("sync_contacts", json!({})).await?;

    // Each notification reaches the callback on its own task, so they can
    // arrive in any order.  Progress only goes up, so sorting restores it.
    let mut received = Vec::new();
    while received.len() < 3 {
        received.extend(rx.recv().await);
    }
    received.sort_by(|a, b| a.0.total_cmp(&b.0));
    let page = |done, page: &str| (done, Some(3.0), Some(page.to_owned()));
    assert_eq!(received, [page(1.0, "A-H"), page(2.0, "I-P"), page(3.0, "Q-Z")]);
    client.close().await?;
    Ok(())
}
```

A client asks for progress by sending a progress token with its request.
When there is no token, `report_progress` does nothing, so a handler can
report progress without checking. The fastmcp-sdk client sends a token with
every request; `on_progress` decides only whether it does anything with the
notifications. Progress is advisory: a notification that cannot be sent is
logged with `tracing` and does not fail the handler.

The server sends progress notifications in the order the handler reports
them, but a client may see them in any order: the fastmcp-sdk client, like
any client built on rmcp, runs `on_progress` on a new task for each one,
and some may arrive after the call has returned. Report the total done so
far, not the amount done since the last report, so that a client can keep
the highest value it has seen.

## Request ID

`ctx.request_id()` returns the JSON-RPC ID of the request being handled.
Put it in your own logs to match a server-side record to the call a client
made:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools};
use serde_json::json;

/// Say which request this is.
#[tool]
fn whoami(ctx: Context) -> String {
    format!("request {}", ctx.request_id())
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("contacts").tools(tools![whoami])).await?;

    let result = client.call_tool("whoami", json!({})).await?;

    assert_eq!(result.text(), Some("request 1"));
    client.close().await?;
    Ok(())
}
```

## Values for one request

`ctx.insert(value)` stores a value for the rest of the request, keyed by its
type, and `ctx.get::<T>()` returns a clone of it. Every clone of the
`Context` sees the same values, so a handler can pass its context to helper
functions and let them share what one of them computed. A second value of
the same type replaces the first. Use a type of your own, such as a newtype,
so two parts of a program do not overwrite each other's `String`:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools};
use serde_json::json;

#[derive(Clone)]
struct Tenant(String);

fn resolve_tenant(ctx: &Context, account: &str) {
    ctx.insert(Tenant(format!("tenant-of-{account}")));
}

fn audit_line(ctx: &Context) -> String {
    let tenant = ctx.get::<Tenant>().map_or_else(|| "unknown".to_owned(), |t| t.0);
    format!("exported for {tenant}")
}

/// Export an account's contacts.
#[tool]
fn export_contacts(ctx: Context, account: String) -> String {
    resolve_tenant(&ctx, &account);
    audit_line(&ctx)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("contacts").tools(tools![export_contacts])).await?;

    let result = client.call_tool("export_contacts", json!({ "account": "acme" })).await?;

    assert_eq!(result.text(), Some("exported for tenant-of-acme"));
    client.close().await?;
    Ok(())
}
```

These values last only as long as the request. To keep a value across the
rounds of a call that asks the user for input, use
`ctx.set_request_state`, described in [Elicitation](elicitation.md).

## Server state

`FastMCP::state(value)` registers one value of each type for the whole
server, such as a database pool or an HTTP client. A handler reads it with
a `State<T>` parameter, which [Tools](tools.md) describes, or with
`ctx.state::<T>()`, which returns a clone of the value or `None` when the
server has none. The parameter is the better choice when the handler cannot
work without the value: the server checks that every `State<T>` parameter
has a registered value before it serves any request, and refuses to start
with `Error::MissingState` otherwise. `ctx.state` is for a value the handler
can do without:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools};
use serde_json::json;

#[derive(Clone)]
struct Greeting(&'static str);

/// Greet someone, in the server's greeting when it has one.
#[tool]
fn greet(ctx: Context, name: String) -> String {
    let greeting = ctx.state::<Greeting>().map_or("Hello", |g| g.0);
    format!("{greeting}, {name}!")
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("greeter").state(Greeting("Ahoy")).tools(tools![greet]);
    let client = Client::connect(&mcp).await?;

    let result = client.call_tool("greet", json!({ "name": "Ferris" })).await?;

    assert_eq!(result.text(), Some("Ahoy, Ferris!"));
    client.close().await?;
    Ok(())
}
```

## Cancellation

A client can cancel a request it no longer needs, and the connection can
close while a handler is still running. `ctx.is_cancelled()` reports
whether either has happened, and `ctx.cancelled()` is a future that
completes when one does. Race it against slow work with `tokio::select!` to
stop early:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools, tools::ToolError};
use serde_json::json;

async fn fetch_report() -> String {
    "42 rows".to_owned()
}

/// Build the monthly report.
#[tool]
async fn monthly_report(ctx: Context) -> Result<String, ToolError> {
    tokio::select! {
        report = fetch_report() => Ok(report),
        () = ctx.cancelled() => Err(ToolError::new("the client cancelled the report")),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::connect(&FastMCP::new("reports").tools(tools![monthly_report])).await?;

    let result = client.call_tool("monthly_report", json!({})).await?;

    assert_eq!(result.text(), Some("42 rows"));
    client.close().await?;
    Ok(())
}
```

The server does not abort a handler when its request is cancelled; the
handler decides when to stop. A handler that ignores cancellation runs to
the end, and the server drops its result. When an HTTP server shuts down,
its handlers see cancellation too, but there the server sends each
handler's result to its client and waits for every handler to finish, as
[Running](running.md#shutting-down) describes.

## Extra data and named loggers

`ctx.log_extra(level, message, extra)` sends `{"msg": <message>, "extra":
<extra>}`, where `extra` is any value that serializes to JSON, as Python
FastMCP's `extra` argument does. `ctx.logger(name)` returns a logger whose
messages carry `name` as the notification's `logger` field, as Python's
`logger_name` does; it has the same `log`, `log_extra`, and `log_data`
methods. `ctx.log_data(level, data)` sends `data` exactly as it is, with no
`msg` and `extra` around it, for a client that expects another shape. A
value that cannot be serialized to JSON is logged with `tracing` and sent
as `null`.

```rust
use fastmcp::{Context, FastMCP, LogLevel, client::Client, tool, tools};
use serde_json::{Value, json};
use tokio::sync::mpsc;

/// Import contacts from another system.
#[tool]
async fn import_contacts(ctx: Context) -> String {
    let logger = ctx.logger("importer");
    logger
        .log_extra(LogLevel::Info, "imported", json!({ "count": 3 }))
        .await;
    "done".to_owned()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("contacts").tools(tools![import_contacts]);
    let (tx, mut rx) = mpsc::unbounded_channel::<(Option<String>, Value)>();
    let client = Client::builder()
        .on_log(move |message| {
            let _ = tx.send((message.logger, message.data));
        })
        .connect(&mcp)
        .await?;

    client.call_tool("import_contacts", json!({})).await?;

    let (logger, data) = rx.recv().await.unwrap();
    assert_eq!(logger.as_deref(), Some("importer"));
    assert_eq!(data, json!({ "msg": "imported", "extra": { "count": 3 } }));
    client.close().await?;
    Ok(())
}
```

A [detached](#background-work) context passes the name to its
`ContextSink::log_named`, which by default drops the name and calls `log`.
A sink receives the data as the client would.

## What the client declared

`ctx.meta()` is the request's `_meta`. `ctx.client_id()` reads its
`client_id` key, as Python FastMCP's `client_id` does. It is a label the
client chooses and not an identity: any client can send any value, so do
not authorize on it. The OAuth client a token was issued to is
`ctx.access_token()`'s `client_id`.

`ctx.client_extension(id)` returns the settings the client declared for an
MCP extension, such as `io.modelcontextprotocol/ui`, or `None` when it did
not declare it, and `ctx.client_supports_extension(id)` returns a `bool`. A
2026-07-28 client repeats its capabilities with each request, so both read
this request's.

`ctx.transport()` returns how the client connected: `TransportKind::Stdio`
from `run_stdio`, `TransportKind::StreamableHttp` over HTTP, and
`TransportKind::Memory` for a `Client` connected to the server value in the
same process. Its `as_str()` gives the names Python FastMCP uses, and
`"memory"`. It is `None` for a connection the server did not make, such as
a byte stream a program passes to `serve_io`.

## Calling the server's own components

A handler can call the server it runs in, as a client would: `ctx.read_resource(uri)`
and `ctx.get_prompt(name, arguments)` run a resource or prompt, and
`ctx.list_tools()`, `list_resources()`, `list_resource_templates()`, and
`list_prompts()` return the whole list, with no paging. Use them to build one
resource from another:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    resources::{Params, Resource, ResourceError},
};

async fn names(_: Context, _: Params) -> String {
    "ada, grace".to_owned()
}

async fn greeting(ctx: Context, _: Params) -> Result<String, ResourceError> {
    let names = ctx.read_resource("contacts://names").await?;
    Ok(format!("read {} item of names", names.contents.len()))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("contacts")
        .resource(Resource::new("contacts://names", names)?)
        .resource(Resource::new("contacts://greeting", greeting)?);
    let client = Client::connect(&mcp).await?;

    let read = client.read_resource("contacts://greeting").await?;

    assert_eq!(read.contents.len(), 1);
    client.close().await?;
    Ok(())
}
```

These calls run through the server's [middleware](middleware.md), as a
request from a client does, and keep the request's caller, so a resource
that answers by token sees the same token. They return a `RequestError`.
When the server hides the text of unexpected errors
(`mask_error_details`), an unexpected error from `read_resource` comes back as
`Error reading resource '<uri>'`, and one from `get_prompt` as `Error
rendering prompt '<name>'`, as Python FastMCP raises them; the lists use
`Error listing tools` and its siblings. A protocol error or an error built with
a message passes unchanged. A middleware or resource can also store values with
`ctx.insert`: a call gets a layer of its own, so what it stores does not
replace the caller's values, and it reads the caller's. A middleware that calls
one of them from the hook of the same method calls itself: calls nest at most
32 deep, and a resource that reads itself fails with an error at that depth.
This limit also applies when a prompt calls its own `get_prompt` tool through
`PromptsAsTools`. The nested calls stay on the same task.
A resource or prompt that asks the client for input fails the call, because
an in-process call has no client to ask. Once the server's lifespan has
stopped (its last `Running` or connection ended, until it starts again), every
call fails, including one from a detached context that outlived its request.
Shutdown waits for in-process calls already running before it stops
extensions. A handler calling `Running::stop` on its own server schedules
the stop on another task so it can finish. The tasks extension cancels
its own worker when it stops. A server that never started, or that an
embedded `http_service` serves without `start`, is not stopped.

## Making values from the request

A type that implements `FromContext` can be made from the context by type,
so that code shared by many handlers takes what it needs the way an axum
handler takes extractors. `ctx.extract::<T>().await` makes one. Build what a handler authorizes
on, such as a tenant, from the verified access token, not from `client_id`.
`Context`, `State<T>`, and `AccessToken` implement it, and so does `Option<T>`, which
is `None` when `T` cannot be made. The attribute macros do not fill in a
`FromContext` parameter; take a `Context` and call `extract`.

## HTTP headers

`ctx.http_headers()` returns the headers of the HTTP request that carried
the call, as an `http::HeaderMap`, so a handler can read a header that a
proxy or the caller added, such as a tenant or trace ID. The map leaves
out `authorization`, `cookie`, `proxy-authorization`, and the other headers
that Python FastMCP's `get_http_headers` strips by default (`host`,
`content-length`, `content-type`, `accept`, and the hop-by-hop headers
`connection`, `keep-alive`, `proxy-authenticate`, `proxy-connection`, `te`,
`transfer-encoding`, and `upgrade`, plus `expect` and `mcp-session-id`),
so a handler that copies them to another service does not pass on the
caller's credentials. `ctx.all_http_headers()` returns every header, for a
handler that needs the caller's own `authorization`. Both return `None`
over stdio and in memory, and both need the `http-server` feature, which
is on by default. fastmcp re-exports the `http` crate as `fastmcp::http`, so
code that names `HeaderMap` gets the same version without its own
dependency:

```rust
use fastmcp::{Context, http::HeaderMap, tool};

/// The tenant that a proxy named in the `x-tenant` header.
fn tenant(headers: &HeaderMap) -> Option<&str> {
    headers.get("x-tenant")?.to_str().ok()
}

/// Say which tenant the request is for.
#[tool]
async fn whoami(ctx: Context) -> String {
    ctx.http_headers()
        .and_then(tenant)
        .unwrap_or("no tenant")
        .to_owned()
}

fn main() {
    let _server = fastmcp::FastMCP::new("tenants").tools(fastmcp::tools![whoami]);
}
```

## Background work

A request ends when its handler returns, but an extension can keep working
on it, as a task runner does. `ctx.snapshot()` captures what the request
carried: its ID, method, `_meta`, HTTP headers, and access token. The
`RequestSnapshot` serializes to JSON, so it can wait in a queue, and
`Context::detached` restores it later as a context with no client
connected. A detached context sends its log messages and progress to a
`ContextSink` you give it, and its `cancelled` follows the
`CancellationToken` you give it:

```rust
use fastmcp::{CancellationToken, Context, ContextSink, FastMCP, LogLevel, RequestSnapshot};
use serde_json::{Value, json};

/// Prints what a background handler logs.
struct Printer;

impl ContextSink for Printer {
    async fn log(&self, level: LogLevel, data: Value) {
        tracing::info!(?level, %data, "background log");
    }
}

#[tokio::main]
async fn main() {
    let mcp = FastMCP::new("imports");
    let snapshot: RequestSnapshot = serde_json::from_value(json!({
        "requestId": 1,
        "method": "tools/call",
        "meta": { "io.modelcontextprotocol/logLevel": "info" },
        "httpHeaders": null,
        "accessToken": null,
    }))
    .unwrap();

    let ctx = Context::detached(&mcp.handle(), snapshot, Printer, CancellationToken::new())
        .unwrap();
    ctx.info("still importing").await;
    assert!(ctx.peer().is_none());
}
```

The snapshot holds every header, the access token, and the transport,
credentials included, because a detached handler must see what the live one
saw. Store it as carefully as a token. Printing a snapshot with `{:?}`
replaces the access token and every header whose name contains `auth`,
`cookie`, `token`, `secret`, `password`, `session`, `credential`,
`api-key`, `apikey`, `subscription-key`, `functions-key`, or `dpop`, with `_`
read as `-`; so does printing an `AccessToken`, which also
replaces any claim that holds the bearer token. `all_http_headers` marks
those headers sensitive, and keeps any mark your application set, so printing
its map shows `Sensitive`. The list of names is a deny-list: name a credential
header differently and it prints, so mark it sensitive in your own layer. Serializing
keeps every value, which is how a snapshot is stored.
