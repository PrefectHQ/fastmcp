---
title: Client
description: Connect to an MCP server from Rust, call its tools, read its resources, and render its prompts.
---

The `fastmcp::client` module connects to any MCP server that speaks protocol
version 2026-07-28: a fastmcp-rs server in the same process, a program that
serves stdio, or a server at a URL. Use it to test your own server through
the same calls a real client makes, to call another server from a Rust
program, or to script against one.

The client is a layer over the official Rust SDK, rmcp. Results and handler
arguments are rmcp's protocol types, such as `CallToolResult` and
`ElicitRequestParams`, which fastmcp-rs re-exports as `fastmcp::protocol`.
That module follows rmcp's major version.

## Connect

`Client::connect` takes a target and returns a `Client`. The connection
lasts until you call `client.close()`. The target's type decides how the
client reaches the server:

| Target | Where the server runs | Feature |
| --- | --- | --- |
| `&FastMCP` | In the same process, in memory. | `client` (on by default) |
| `tokio::process::Command` or `std::process::Command` | In a program that the client starts and speaks to over its standard input and output. | `client` (on by default) |
| `&str` or `String` | At a Streamable HTTP endpoint, such as `http://127.0.0.1:8000/mcp`. | `http-client` (opt in) |

In memory is the quickest way to reach a server you built in the same
program, and it is what tests use (see [Testing](testing.md)):

```rust
use fastmcp::{FastMCP, client::Client};

#[tokio::main]
async fn main() {
    let server = FastMCP::new("notes").instructions("Search before you write.");
    let client = Client::connect(&server).await.unwrap();

    assert_eq!(client.protocol_version().as_str(), "2026-07-28");
    assert_eq!(client.server_info().unwrap().name, "notes");
    assert_eq!(client.instructions(), Some("Search before you write."));
    client.close().await.unwrap();
}
```

`server_info` returns the server's name and version, `instructions`
returns its instructions, and `server_capabilities` returns what it
declared it serves, such as tools or the skills extension, all from the
`server/discover` result.

### Timeouts

By default a request waits as long as the server takes. `ClientBuilder`
sets two limits, and a request or connection that goes past one fails with
`ClientError::Timeout`:

- `timeout(limit)` applies to each request, such as `call_tool`.
- `init_timeout(limit)` applies to `connect`, which includes starting a
  program and its first answer.

```rust
use std::time::Duration;

use fastmcp::{Context, FastMCP, client::{Client, ClientError}, tool, tools};
use serde_json::json;

/// Wait until the client gives up.
#[tool]
async fn stall(ctx: Context) {
    ctx.cancelled().await;
}

#[tokio::main]
async fn main() {
    let server = FastMCP::new("slow").tools(tools![stall]);
    let client = Client::builder()
        .init_timeout(Duration::from_secs(10))
        .timeout(Duration::from_millis(100))
        .connect(&server)
        .await
        .unwrap();

    let error = client.call_tool("stall", json!({})).await.unwrap_err();

    assert!(matches!(error, ClientError::Timeout(_)));
    client.close().await.unwrap();
}
```

### Over HTTP

URL targets need the `http-client` feature, which is off by default because
it adds an HTTP client, reqwest with rustls, to your build:

```toml
[dependencies]
fastmcp-rs = { git = "https://github.com/prefectlabs/fastmcp-rs", features = ["http-client"] }
```

Any string that does not start with `http://` or `https://` is
`ClientError::UnsupportedTarget`. Here the client reaches a server that
serves HTTP on a free port:

```rust
use fastmcp::{FastMCP, client::Client, transport::HttpConfig};
use tokio::{net::TcpListener, sync::oneshot};

#[tokio::main]
async fn main() {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let serving = tokio::spawn(async move {
        FastMCP::new("notes")
            .serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });

    let client = Client::connect(url.as_str()).await.unwrap();
    assert_eq!(client.server_info().unwrap().name, "notes");
    client.close().await.unwrap();

    stop.send(()).unwrap();
    serving.await.unwrap().unwrap();
}
```

### A program over stdio

A `tokio::process::Command` or `std::process::Command` target starts the
program and speaks MCP over its standard input and output. Its standard
error goes to your program's standard error unless
`ClientBuilder::stderr` names another place, such as `Stdio::null()` or a
`std::fs::File`; the command's own standard error setting is replaced.
Building a tokio `Command` needs tokio's `process` feature in your own
`Cargo.toml`:

```toml
[dependencies]
tokio = { version = "1", features = ["macros", "process", "rt-multi-thread"] }
```

```rust no_run
use fastmcp::client::Client;
use serde_json::json;
use tokio::process::Command;

#[tokio::main]
async fn main() -> Result<(), fastmcp::client::ClientError> {
    let mut command = Command::new("./notes-server");
    command.env("FASTMCP_TRANSPORT", "stdio");
    let client = Client::connect(command).await?;

    let result = client.call_tool("search_notes", json!({ "query": "rust" })).await?;
    println!("{}", result.text().unwrap_or_default());
    client.close().await
}
```

`client.close()` closes the program's standard input and waits for it to
exit. Dropping the client without closing it kills the program instead,
even when the tokio runtime shuts down first. A program that cannot be
started is `ClientError::Spawn`, with the `std::io::Error` from the
operating system:

```rust
use std::process::{Command, Stdio};

use fastmcp::client::{Client, ClientError};

#[tokio::main]
async fn main() {
    let command = Command::new("/no/such/server");

    let error = Client::builder()
        .stderr(Stdio::null())
        .connect(command)
        .await
        .unwrap_err();

    assert!(matches!(error, ClientError::Spawn(_)));
}
```

### The protocol version

The client speaks only protocol version 2026-07-28. When a server speaks
only older versions, `Client::connect` returns
`ClientError::UnsupportedProtocol`, or `ClientError::Connect` when the
server does not know `server/discover` at all. [Protocol](protocol.md)
describes both.

## Call tools

`call_tool` takes the tool's name and its arguments as a JSON object, and
returns a `ToolCallResult`. Arguments that are not an object, such as
`json!([1])`, are `ClientError::Decode` before anything is sent.
`data::<T>()` decodes the result's `structuredContent` into a `T`, `text()`
returns the first text block, and `raw()` returns the whole
`CallToolResult`:

```rust
use fastmcp::{FastMCP, Json, client::Client, tool, tools};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::json;

#[derive(Serialize, Deserialize, JsonSchema, Debug, PartialEq)]
struct Note {
    title: String,
    words: usize,
}

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

/// Read a note by its title.
#[tool]
fn read_note(title: String) -> Json<Note> {
    Json(Note { title, words: 120 })
}

#[tokio::main]
async fn main() {
    let server = FastMCP::new("notes").tools(tools![add, read_note]);
    let client = Client::connect(&server).await.unwrap();

    let sum = client.call_tool("add", json!({ "a": 2, "b": 3 })).await.unwrap();
    assert_eq!(sum.data::<i64>().unwrap(), 5);
    assert_eq!(sum.text(), Some("5"));

    let note = client.call_tool("read_note", json!({ "title": "Ideas" })).await.unwrap();
    let expected = Note { title: "Ideas".to_owned(), words: 120 };
    assert_eq!(note.data::<Note>().unwrap(), expected);
    assert!(note.raw().structured_content.is_some());

    client.close().await.unwrap();
}
```

A tool that fails returns a result with `isError` set, and `call_tool`
turns that into `ClientError::Tool`. Its `ToolCallError` has the failed
tool's name in `tool()`, the error's text in `message()` (every text block,
one per line), and the whole result in `raw()`. Arguments that do not
match the tool's input schema fail the same way, with a message that
starts `invalid arguments:`. `call_tool_raw` skips the check, and returns a
failed result as `Ok`:

```rust
use fastmcp::{
    FastMCP,
    client::{Client, ClientError},
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

/// Divide one number by another.
#[tool]
fn divide(a: f64, b: f64) -> Result<f64, ToolError> {
    if b == 0.0 {
        return Err(ToolError::new("cannot divide by zero"));
    }
    Ok(a / b)
}

#[tokio::main]
async fn main() {
    let server = FastMCP::new("calculator").tools(tools![divide]);
    let client = Client::connect(&server).await.unwrap();

    let error = client.call_tool("divide", json!({ "a": 1, "b": 0 })).await.unwrap_err();
    assert!(matches!(&error, ClientError::Tool(e) if e.message() == "cannot divide by zero"));

    let error = client.call_tool("divide", json!({ "a": 1 })).await.unwrap_err();
    assert!(matches!(&error, ClientError::Tool(e) if e.message().starts_with("invalid arguments:")));

    let raw = client.call_tool_raw("divide", json!({ "a": 1, "b": 0 })).await.unwrap();
    assert_eq!(raw.is_error, Some(true));

    client.close().await.unwrap();
}
```

A tool name the server does not have is a JSON-RPC error, not a tool
result, so it comes back as `ClientError::Protocol`. Its `ProtocolError`
has `code()`, `message()`, and `data()`; an unknown tool is -32602, invalid
params.

## List, read, and render

`list_tools`, `list_resources`, `list_resource_templates`, and
`list_prompts` return every item the server lists, following the pages of
a paginated list to the end. `read_resource` reads a resource by URI, and
`get_prompt` renders a prompt with a JSON object of arguments. Each returns
rmcp's protocol type:

```rust
use fastmcp::{
    FastMCP,
    client::{Client, ClientError},
    prompt, prompts,
    prompts::Message,
    protocol::{ContentBlock, ResourceContents},
    resource, resources, tool, tools,
};
use serde_json::json;

/// Search the notes.
#[tool]
fn search_notes(query: String) -> String {
    format!("a note about {query}")
}

/// Today's note.
#[resource("notes://today")]
fn today() -> &'static str {
    "Buy milk."
}

/// A note by its title.
#[resource("notes://{title}")]
fn note(title: String) -> String {
    format!("The note called {title}.")
}

/// Summarize a note.
#[prompt]
fn summarize(title: String) -> Vec<Message> {
    vec![Message::user(format!("Summarize the note called {title}."))]
}

fn text(contents: &ResourceContents) -> &str {
    match contents {
        ResourceContents::TextResourceContents { text, .. } => text,
        _ => "",
    }
}

#[tokio::main]
async fn main() {
    let server = FastMCP::new("notes")
        .tools(tools![search_notes])
        .resources(resources![today, note])
        .prompts(prompts![summarize]);
    let client = Client::connect(&server).await.unwrap();

    assert_eq!(client.list_tools().await.unwrap()[0].name, "search_notes");
    assert_eq!(client.list_resources().await.unwrap()[0].uri, "notes://today");
    let templates = client.list_resource_templates().await.unwrap();
    assert_eq!(templates[0].uri_template, "notes://{title}");
    assert_eq!(client.list_prompts().await.unwrap()[0].name, "summarize");

    let today = client.read_resource("notes://today").await.unwrap();
    assert_eq!(text(&today.contents[0]), "Buy milk.");
    let ideas = client.read_resource("notes://ideas").await.unwrap();
    assert_eq!(text(&ideas.contents[0]), "The note called ideas.");

    let rendered = client.get_prompt("summarize", json!({ "title": "ideas" })).await.unwrap();
    let ContentBlock::Text(message) = &rendered.messages[0].content else {
        panic!("expected text");
    };
    assert_eq!(message.text, "Summarize the note called ideas.");

    let error = client.read_resource("files://missing").await.unwrap_err();
    assert!(matches!(error, ClientError::Protocol(e) if e.code() == -32602));

    client.close().await.unwrap();
}
```

A URI that matches no resource or template, and a prompt name the server
does not have, are `ClientError::Protocol` with code -32602.

## Answer the server

A server can ask the client for input in the middle of a tool call, and
send log messages and progress while it works. `Client::builder()` returns
a `ClientBuilder` that takes a callback for each, and its `connect` takes
the same targets as `Client::connect`.

### Elicitation

When a tool asks for input (see [Elicitation](elicitation.md)), the call
ends with an input-required result. The client calls the `on_elicitation`
callback once for each question, sends the answers back, and calls the tool
again, for up to 10 rounds. `call_tool` returns the final result, so the
rounds are invisible to your code.

The client declares the elicitation capability only when it has this
callback. Without it, the server does not ask, and the tool call fails with
a tool error that names the missing capability.

```rust
use fastmcp::{
    Context, FastMCP,
    client::Client,
    elicitation::Elicitation,
    protocol::{ElicitRequestParams, ElicitResult, ElicitationAction},
    tool, tools,
    tools::ToolError,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::json;

#[derive(Deserialize, JsonSchema)]
struct Confirm {
    confirmed: bool,
}

/// Delete a note after the user confirms.
#[tool]
fn delete_note(ctx: Context, title: String) -> Result<String, ToolError> {
    match ctx.elicit::<Confirm>("confirm", format!("Delete {title}?"))? {
        Elicitation::Accept(Confirm { confirmed: true }) => Ok(format!("deleted {title}")),
        _ => Ok("nothing deleted".to_owned()),
    }
}

async fn confirm(request: ElicitRequestParams) -> ElicitResult {
    let ElicitRequestParams::FormElicitationParams { message, .. } = request else {
        return ElicitResult::new(ElicitationAction::Decline);
    };
    assert_eq!(message, "Delete ideas?");
    let mut result = ElicitResult::new(ElicitationAction::Accept);
    result.content = Some(json!({ "confirmed": true }));
    result
}

#[tokio::main]
async fn main() {
    let server = FastMCP::new("notes").tools(tools![delete_note]);
    let client = Client::builder().on_elicitation(confirm).connect(&server).await.unwrap();

    let result = client.call_tool("delete_note", json!({ "title": "ideas" })).await.unwrap();
    assert_eq!(result.text(), Some("deleted ideas"));
    client.close().await.unwrap();
}
```

A real callback shows the message and the requested form to a user, and
returns `Accept` with the form's values, `Decline`, or `Cancel`.

### Logs and progress

In protocol version 2026-07-28, a server sends log messages for a request
only when the request asks for them. A client with an `on_log` callback
asks for messages at every level on each request; a client without one
gets none. The client sends a progress token with each tool call, so a
tool's progress reaches the `on_progress` callback.

rmcp runs each callback on a new task as its notification arrives, so one
can run after the call that caused it returns, and two notifications can
reach their callbacks in either order. This example passes them through a
channel and waits for them:

```rust
use fastmcp::{Context, FastMCP, client::Client, tool, tools};
use serde_json::json;
use tokio::sync::mpsc;

/// Export every note.
#[tool]
async fn export_notes(ctx: Context) -> &'static str {
    ctx.info("exporting").await;
    ctx.report_progress(1.0, Some(1.0), None).await;
    "exported"
}

#[tokio::main]
async fn main() {
    let (logs, mut log_rx) = mpsc::unbounded_channel();
    let (progress, mut progress_rx) = mpsc::unbounded_channel();
    let server = FastMCP::new("notes").tools(tools![export_notes]);
    let client = Client::builder()
        .on_log(move |message| drop(logs.send(message.data)))
        .on_progress(move |update| drop(progress.send((update.progress, update.total))))
        .connect(&server)
        .await
        .unwrap();

    client.call_tool("export_notes", json!({})).await.unwrap();

    assert_eq!(log_rx.recv().await, Some(json!("exporting")));
    assert_eq!(progress_rx.recv().await, Some((1.0, Some(1.0))));
    client.close().await.unwrap();
}
```

The 2026-07-28 revision deprecates logging, and rmcp marks
`LoggingMessageNotificationParam`, the callback's argument, as deprecated.
Code that names the type gets a deprecation warning; silence it with
`#[expect(deprecated, reason = "...")]` on that item.

## Skills

`list_skills`, `get_skill`, and `read_skill` read the skills a server
serves under the `io.modelcontextprotocol/skills` extension. `read_skill`
checks every file against the size and digest the server promised and
returns a `fastmcp::skills::Skill`. [Skills](skills.md) covers them.

## Errors

Every client method returns `Result<_, ClientError>`:

| Variant | When |
| --- | --- |
| `Tool` | The tool ran and returned a result with `isError: true`. |
| `Protocol` | The server answered with a JSON-RPC error, such as an unknown tool, resource, or prompt. |
| `Decode` | Arguments are not a JSON object, or `data::<T>()` cannot decode the result. |
| `Connect` | The connection could not be opened, or it failed. |
| `UnsupportedProtocol` | The server does not speak MCP 2026-07-28. |
| `UnsupportedTarget` | A string target is not an `http(s)://` URL. |
| `Spawn` | The program of a `Command` target could not be started. |
| `Skill` | A skill read from the server is not valid. |
| `Timeout` | The server did not answer within the `timeout` or `init_timeout` the builder set. |

`ClientError` is `#[non_exhaustive]`, so a `match` on it needs a `_` arm.

## Close

`client.close()` ends the connection. For a server in memory it also waits
for the server to stop, and for a program over stdio it closes the
program's standard input and waits for it to exit. Close every client you
connect: a dropped client kills a stdio program rather than letting it
exit.
