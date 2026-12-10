---
title: Testing
description: Test a server through a real client, in memory or over stdio and HTTP.
---

Test an MCP server the way a client uses it: list the tools, call one, and
check the schema, the result, and the errors the client receives. A test
that calls a handler directly skips the parts most likely to go wrong, such
as the input schema built from the function's parameters, argument
validation, and how a returned value turns into content.

fastmcp-rs's `Client` connects to a server inside the test process, with no
ports, no subprocess, and no sleeps, so tests run in parallel and finish in
milliseconds. When behavior depends on the transport, the same calls run
over stdio and HTTP too.

The examples on this page are programs, so that the documentation's own
tests run them: `main` calls each test function. In your crate, mark each of
these functions `#[tokio::test]` and drop `main`.

## Build the server in one function

Put the server's construction in a function that the program's `main` and
the tests both call, so the tests check the server the program serves:

```rust no_run
use fastmcp::{FastMCP, tool, tools, tools::ToolError};

/// Greet someone by name.
#[tool]
fn greet(
    /// Who to greet.
    name: String,
) -> Result<String, ToolError> {
    if name.is_empty() {
        return Err(ToolError::new("name must not be empty"));
    }
    Ok(format!("Hello, {name}!"))
}

fn server() -> FastMCP {
    FastMCP::new("greeter").tools(tools![greet])
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}
```

In a binary crate, the tests go in a `#[cfg(test)] mod tests` at the bottom
of `main.rs`, where `server()` is in scope. In a library crate, make
`server()` public and test it from `tests/`.

## Connect a client

`Client::connect(&server())` serves the server in memory and returns a
client connected to it. A test is a call and a check, followed by
`client.close()`:

```rust
use fastmcp::{
    FastMCP,
    client::{Client, ClientError},
    tool, tools,
    tools::ToolError,
};
use serde_json::json;

/// Greet someone by name.
#[tool]
fn greet(name: String) -> Result<String, ToolError> {
    if name.is_empty() {
        return Err(ToolError::new("name must not be empty"));
    }
    Ok(format!("Hello, {name}!"))
}

fn server() -> FastMCP {
    FastMCP::new("greeter").tools(tools![greet])
}

async fn greet_says_hello() {
    let client = Client::connect(&server()).await.unwrap();

    let result = client.call_tool("greet", json!({ "name": "Ada" })).await.unwrap();

    assert_eq!(result.text(), Some("Hello, Ada!"));
    client.close().await.unwrap();
}

async fn greet_refuses_an_empty_name() {
    let client = Client::connect(&server()).await.unwrap();

    let error = client.call_tool("greet", json!({ "name": "" })).await.unwrap_err();

    assert!(matches!(&error, ClientError::Tool(e) if e.message() == "name must not be empty"));
    client.close().await.unwrap();
}

#[tokio::main]
async fn main() {
    greet_says_hello().await;
    greet_refuses_an_empty_name().await;
}
```

A tool error reaches the client as `ClientError::Tool`, so a test of a
failure checks the message the client sees. [Client](client.md) lists the
other errors.

Each `Client::connect(&server)` serves its own copy of the server, so tests
share nothing and can run in any order. For a table of cases, the
[rstest](https://docs.rs/rstest) crate's `#[case]` works with
`#[tokio::test]`: give the test function a parameter for each column of the
table.

### Schemas

The input schema is part of what the client sees, so it is worth a test.
`list_tools` returns each tool with its schema, and comparing the schema to
a `json!` value shows exactly what changed when a test fails. The
[insta](https://docs.rs/insta) crate's inline JSON snapshots do the same
with less typing.

```rust
use fastmcp::{FastMCP, client::Client, tool, tools};
use serde_json::{Value, json};

/// Greet someone by name.
#[tool]
fn greet(
    /// Who to greet.
    name: String,
) -> String {
    format!("Hello, {name}!")
}

async fn greet_has_a_described_name() {
    let client = Client::connect(&FastMCP::new("greeter").tools(tools![greet])).await.unwrap();

    let tools = client.list_tools().await.unwrap();
    let schema = Value::Object((*tools[0].input_schema).clone());

    assert_eq!(schema["properties"]["name"], json!({ "type": "string", "description": "Who to greet." }));
    assert_eq!(schema["required"], json!(["name"]));
    client.close().await.unwrap();
}

#[tokio::main]
async fn main() {
    greet_has_a_described_name().await;
}
```

## Answers, logs, and progress

A test of a tool that asks for input connects with
`Client::builder().on_elicitation(..)`, whose callback returns the answer the
test needs; [Elicitation](elicitation.md) and [Client](client.md#elicitation)
show it. A client without that callback gets the error a real client
without elicitation would get.

Log messages and progress notifications reach the `on_log` and
`on_progress` callbacks as they arrive, which can be after the call that
sent them returns, and in any order, because rmcp runs each callback on its
own task. Send them into a `tokio::sync::mpsc` channel, await `recv()` for
each one you expect, and sort them before you compare, as in [Logs and progress](client.md#logs-and-progress),
rather than sleeping: the test is then as fast as the server, and fails
with the test runner's timeout when a notification never comes.

## Every transport

Memory is enough for most tests. Run a test over stdio or HTTP when the
behavior could differ between them, such as the Host and Origin checks,
which apply only to HTTP, or anything that depends on how a process starts
and stops.

### HTTP

`serve_http` serves on a listener you bind, so a test can bind port 0 and
let the operating system pick a free port. The client's URL target needs
the `http-client` feature; turn it on for tests only with a dev-dependency:

```toml
[dev-dependencies]
fastmcp-rs = { git = "https://github.com/prefectlabs/fastmcp-rs", features = ["http-client"] }
```

```rust
use fastmcp::{FastMCP, client::Client, tool, tools, transport::HttpConfig};
use serde_json::json;
use tokio::{net::TcpListener, sync::oneshot};

/// Greet someone by name.
#[tool]
fn greet(name: String) -> String {
    format!("Hello, {name}!")
}

fn server() -> FastMCP {
    FastMCP::new("greeter").tools(tools![greet])
}

async fn greet_says_hello_over_http() {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let shutdown = async move { drop(stopped.await) };
    let serving = tokio::spawn(async move {
        server().serve_http(listener, HttpConfig::default(), shutdown).await
    });

    let client = Client::connect(url.as_str()).await.unwrap();
    let result = client.call_tool("greet", json!({ "name": "Ada" })).await;
    client.close().await.unwrap();
    stop.send(()).unwrap();

    assert_eq!(result.unwrap().text(), Some("Hello, Ada!"));
    assert!(serving.await.unwrap().is_ok());
}

#[tokio::main]
async fn main() {
    greet_says_hello_over_http().await;
}
```

To test the Host and Origin checks without a socket, send requests to
`http_service_with(&config)` with tower's `ServiceExt::oneshot`.

### Stdio

To test the program itself, run its binary as a `tokio::process::Command`
target. In an integration test of a binary crate, Cargo gives the binary's
path in the `CARGO_BIN_EXE_<name>` environment variable at compile time.
Building a `Command` needs tokio's `process` feature:

```toml
[dev-dependencies]
tokio = { version = "1", features = ["macros", "process", "rt-multi-thread"] }
```

```rust no_run
use fastmcp::client::Client;
use serde_json::json;
use tokio::process::Command;

async fn greet_says_hello_over_stdio() {
    // In tests/stdio.rs of a package with a binary named greeter, this is
    // Command::new(env!("CARGO_BIN_EXE_greeter")).
    let mut command = Command::new("target/debug/greeter");
    command.env("FASTMCP_TRANSPORT", "stdio");
    let client = Client::connect(command).await.unwrap();

    let result = client.call_tool("greet", json!({ "name": "Ada" })).await;
    client.close().await.unwrap();

    assert_eq!(result.unwrap().text(), Some("Hello, Ada!"));
}

#[tokio::main]
async fn main() {
    greet_says_hello_over_stdio().await;
}
```

End every such test with `client.close().await`. It closes the program's
standard input, which makes `run` return, and waits for the program to
exit. A dropped client kills the program instead, so the program never
runs its own shutdown, and a coverage tool never gets the program's
profile.

A program that serves HTTP can bind port 0 too, with `FASTMCP_PORT=0`.
`serve_http` logs `listening on http://<address><path>` through `tracing`,
so a program that installs a `tracing` subscriber writing to standard
error tells the test where it listens: pipe the child's standard error,
read lines until one contains `listening on `, and connect to the URL after
it.

## Call a handler directly

`#[tool]`, `#[resource]`, and `#[prompt]` leave the function callable, so a
unit test can call it without a server:

```rust
use fastmcp::tool;

/// Add two numbers.
#[tool]
fn add(a: i64, b: i64) -> i64 {
    a + b
}

fn main() {
    assert_eq!(add(2, 3), 5);
}
```

This is useful for logic inside the handler, but it does not check the
schema, the validation, or the result the client receives. A handler that
takes a `Context` cannot be called this way, because only the server makes
a `Context`; test it through a client.

## Run the tests

```sh
cargo test
```

Tests through the in-memory client need no setup and no network, so they
run in parallel. [cargo-nextest](https://nexte.st) runs each test in its own
process and can shuffle their order, which catches tests that depend on
each other.
