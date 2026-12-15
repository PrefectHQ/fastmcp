---
title: Middleware
description: Run code around every request a server answers, to log it, check it, change its arguments or result, retry it, or turn its errors into others.
---

Some code belongs around every request rather than inside one tool: a log
line per request, a check that the caller may read a resource, a retry of
a call that hit a flaky upstream. Middleware is that code. A middleware
implements `fastmcp::middleware::Middleware`, and `FastMCP::middleware`
adds it to the server.

Each hook gets the request and a `next` that runs the rest of the chain:
the later middleware, then the handler. A hook can change what it passes
to `next`, change what `next` returns, call `next` more than once, or
answer without calling it. Every hook has a default that calls `next`, so
a middleware implements only the hooks it needs.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    tool, tools,
};
use serde_json::json;
use std::sync::{Arc, Mutex};

/// Records the method of every request.
struct Methods(Arc<Mutex<Vec<String>>>);

impl Middleware for Methods {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        self.0.lock().unwrap().push(message.method().to_owned());
        next.run(message).await
    }
}

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let methods = Arc::new(Mutex::new(Vec::new()));
    let mcp = FastMCP::new("calculator")
        .tools(tools![add])
        .middleware(Methods(Arc::clone(&methods)));
    let client = Client::connect(&mcp).await?;

    client.call_tool("add", json!({ "a": 1, "b": 2 })).await?;
    client.close().await?;

    assert_eq!(*methods.lock().unwrap(), ["server/discover", "tools/call"]);
    Ok(())
}
```

## Hooks

| Hook | Runs for |
| --- | --- |
| `on_message` | Every request, and every notification over stdio. |
| `on_request` | Every request. |
| `on_notification` | Every notification over stdio. |
| `on_discover` | `server/discover`. |
| `on_call_tool` | `tools/call`. |
| `check_resource_access`, then `on_read_resource` | `resources/read`. |
| `on_get_prompt` | `prompts/get`. |
| `on_complete` | `completion/complete`. |
| `on_list_tools`, `on_list_resources`, `on_list_resource_templates`, `on_list_prompts` | The four lists. |

Within one middleware, `on_message` runs first, then `on_request` or
`on_notification`, then the hook for the request's method. The first
middleware added runs outermost: its hooks run before, and finish after,
those of every middleware added later.

The generic hooks, `on_message`, `on_request`, and `on_notification`, see
a `Message`. `message.method()` is the method, `message.params()` is the
params as JSON, and `message.context()` is the request's `Context`, or
`None` for a notification. A generic hook can pass the message on, fail
the request, or call `next` again with a clone of the message; it cannot
change the params or build a `Reply` of its own. To change a request or
its result, use the hook for its method.

`FastMCP::middleware` works on a server that is already serving. The next
request runs the new middleware.

## Change a call

`on_call_tool` gets the call's params and returns its result. This
middleware adds an argument to every call:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse},
    tool, tools,
};
use serde_json::json;

/// Sends every greeting in French unless the caller chose a language.
struct French;

impl Middleware for French {
    async fn on_call_tool(
        &self,
        mut params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let arguments = params.arguments.get_or_insert_default();
        arguments.entry("language").or_insert(json!("fr"));
        next.run(params, ctx).await
    }
}

/// Greet someone.
#[tool]
fn greet(name: String, language: String) -> String {
    match language.as_str() {
        "fr" => format!("Bonjour, {name}"),
        _ => format!("Hello, {name}"),
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("greeter").tools(tools![greet]).middleware(French);
    let client = Client::connect(&mcp).await?;

    let result = client.call_tool("greet", json!({ "name": "Ada" })).await?;
    client.close().await?;

    assert_eq!(result.text(), Some("Bonjour, Ada"));
    Ok(())
}
```

`CallToolResponse` is either a `CallToolResult` or, when the tasks
extension runs the call as a task, a `CreateTaskResult`. A hook passes
either one on.

## Filter a list

A list hook gets every item the server has, before the server cuts the
list into pages, and returns the items the client should see. The server
pages what the outermost middleware returns. This middleware hides every
tool tagged `admin`:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    protocol::{JsonObject, Tool},
    tools,
};

/// Hides the tools tagged `admin`.
struct HidesAdmin;

fn is_admin(tool: &Tool) -> bool {
    let tags = tool.meta.as_ref().and_then(|meta| meta.get("fastmcp"));
    let tags = tags.and_then(|fastmcp| fastmcp.get("tags"));
    tags.and_then(|tags| tags.as_array())
        .is_some_and(|tags| tags.iter().any(|tag| tag == "admin"))
}

impl Middleware for HidesAdmin {
    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        let mut tools = next.run((), ctx).await?;
        tools.retain(|tool| !is_admin(tool));
        Ok(tools)
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let reset = tools::Tool::new("reset", |_: Context, _: JsonObject| async {}).tags(["admin"]);
    let status = tools::Tool::new("status", |_: Context, _: JsonObject| async { "ok" });
    let mcp = FastMCP::new("ops")
        .tools(vec![reset, status])
        .middleware(HidesAdmin);
    let client = Client::connect(&mcp).await?;

    let tools = client.list_tools().await?;
    client.close().await?;

    let names: Vec<_> = tools.iter().map(|tool| tool.name.as_ref()).collect();
    assert_eq!(names, ["status"]);
    Ok(())
}
```

Hiding a tool from the list does not stop a client from calling it by
name. To refuse the call too, fail it in `on_call_tool`.

## Look up a component

`ServerHandle::get_tool(name)`, `get_resource(uri)`,
`get_resource_template(uri)`, and `get_prompt(name)` return the
definition of one registered component, or `None`. Tool lookup also checks
[injected tools](builtin-middleware.md#inject-tools). None of these
lookups runs list hooks, so a hook can look up the tool a call names
even when a list hook hides it.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Middleware, Next, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse, JsonObject},
    tools,
};
use serde_json::json;

/// Refuses every call to a tool tagged `admin`.
struct RefusesAdmin;

impl Middleware for RefusesAdmin {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let tool = ctx.server().get_tool(&params.name);
        let meta = tool.and_then(|tool| tool.meta).map(|meta| json!(meta));
        if meta.is_some_and(|meta| meta["fastmcp"]["tags"] == json!(["admin"])) {
            return Err(RequestError::new("admin tools are turned off"));
        }
        next.run(params, ctx).await
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let reset = tools::Tool::new("reset", |_: Context, _: JsonObject| async {}).tags(["admin"]);
    let mcp = FastMCP::new("ops").tool(reset).middleware(RefusesAdmin);
    let client = Client::connect(&mcp).await?;

    let result = client.call_tool_raw("reset", json!({})).await?;
    client.close().await?;

    assert_eq!(result.is_error, Some(true));
    Ok(())
}
```

## Check access to a resource

`check_resource_access` runs before `on_read_resource`, for every read. An
error refuses the read, and neither `on_read_resource` nor the resource
runs. Its default allows every read. `skills/list`, `skills/get`, and
`resources/directory/read` also run it for each file of each skill, and
leave out a skill with a file it refuses, as Python does.

## Errors

Every hook returns `Result<_, RequestError>`. A hook builds one in one of
three ways:

| Built with | The client sees |
| --- | --- |
| `RequestError::new("text")` | The text, with code -32603, even when the server masks errors. |
| `RequestError::protocol(error)`, or `?` on an rmcp `ErrorData` | That protocol error, unchanged. |
| `?` on any other error | Its text with code -32603, or, when the server masks errors, "the request failed with an unexpected error". |

For `tools/call`, every error but a protocol error reaches the client as
a result with `isError: true`, as a tool's own error does. An unknown
tool is a protocol error (-32602) and stays one.

When a tool, resource, or prompt fails, its middleware sees an `Err`
whose `cause()` is the error the handler returned, so a middleware can
decide what to do from the error's type. The server masks the error once,
after the outermost middleware returns, so `mask_error_details` changes
only what the client sees. This middleware retries a call once when the
upstream refused the connection:

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    middleware::{Message, MessageNext, Middleware, Reply, RequestError},
    protocol::JsonObject,
    tools,
};
use serde_json::json;
use std::{
    io,
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
};

/// Runs a request again when it failed with a refused connection.
struct RetriesRefused;

fn refused(error: &RequestError) -> bool {
    let cause = error.cause().and_then(|cause| cause.downcast_ref::<io::Error>());
    cause.is_some_and(|cause| cause.kind() == io::ErrorKind::ConnectionRefused)
}

impl Middleware for RetriesRefused {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        match next.run(message.clone()).await {
            Err(error) if refused(&error) => next.run(message).await,
            outcome => outcome,
        }
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = Arc::clone(&calls);
    let fetch = tools::Tool::new("fetch", move |_: Context, _: JsonObject| {
        let call = counted.fetch_add(1, Ordering::SeqCst);
        async move {
            match call {
                0 => Err(io::Error::from(io::ErrorKind::ConnectionRefused)),
                _ => Ok("fetched"),
            }
        }
    });
    let mcp = FastMCP::new("fetcher").tool(fetch).middleware(RetriesRefused);
    let client = Client::connect(&mcp).await?;

    client.call_tool("fetch", json!({})).await?;
    client.close().await?;

    assert_eq!(calls.load(Ordering::SeqCst), 2);
    Ok(())
}
```

A hook that panics fails its own request with -32603, and the server keeps
serving.

## Notifications

Over stdio, and over the in-memory connection that `Client::connect(&mcp)`
opens, `on_message` and `on_notification` run for every notification the
client sends after its first request other than `server/discover`:
`notifications/initialized`, `notifications/cancelled`,
`notifications/progress`, `notifications/roots/list_changed`, and any
custom notification. rmcp drops a notification that arrives before then.

Over Streamable HTTP, they run for every POST whose body is a JSON-RPC
notification, an object with a `method` and no `id`, as Python FastMCP
runs them. rmcp answers a notification with `202 Accepted` and does not pass
it on to the server in stateless mode, so the HTTP service reads the body,
runs the hooks, and then hands the same bytes to rmcp, which still answers
202. The hooks run after the Host, Origin, and bearer token checks, so a
refused request runs none, and the body must fit `max_request_body_bytes`.
A body that is not JSON, a request, or anything else is left to rmcp.
The message has no `Context`, because a notification
is not a request. An error or a panic in a notification hook is logged,
and the notification is dropped, since there is no one to answer.

## Differences from Python FastMCP

- The generic hooks cannot change a message or answer a request; the hook
  for the method can.
- A notification's message has no `Context`.
- List hooks get and return the protocol definitions, not the components.
- An unknown tool is a protocol error (-32602), not an `isError` result.
- `check_resource_access` runs for every read, even when a middleware
  overrides `on_read_resource`.
