---
title: Protocol
description: fastmcp-sdk 0.1.0 speaks MCP 2026-07-28 only; what older clients and older servers see.
---

fastmcp-sdk 0.1.0 speaks one revision of the Model Context Protocol:
2026-07-28. The server answers nothing older, and the client connects to
nothing older. Python FastMCP and FastMCP for TypeScript also serve the 2025
revisions; use one of them when you must reach clients that have not moved
to 2026-07-28.

## What 2026-07-28 changes

The 2026-07-28 revision is stateless. A client does not open a session with
an `initialize` handshake. It sends `server/discover` to learn the server's
name, version, instructions, and capabilities, and every later request
carries the protocol version, the client's information, and its
capabilities in `_meta`. Any replica of a server can answer any request,
which is why fastmcp-sdk keeps no transport sessions. Tools can still share
[application state](sessions.md) across calls.

A few other parts of the revision show up in this library:

- A tool call that needs the user's input ends with an input-required
  result, and the client calls again with the answers.
  [Elicitation](elicitation.md) covers how a tool asks.
- A client declares its capabilities with every request, and the server
  must not ask it for input it did not declare. When a tool asks a client
  that did not declare elicitation, the call fails with the JSON-RPC error
  -32021, whose data names the missing capability in
  `requiredCapabilities`.
- Without a handshake to carry `serverInfo`, the server puts its name and
  version in the `_meta` of every result, under
  `io.modelcontextprotocol/serverInfo`, and declares the `logging`
  capability because any handler can send log messages.
- List results and resource reads carry `ttlMs` and `cacheScope` hints,
  which `FastMCP::cache` sets; see
  [Running](running.md#caching-and-pagination).
- The revision deprecates server logging, but clients still read log
  notifications, so `Context`'s log methods still send them; see
  [Context](context.md). rmcp marks its logging types deprecated, so code
  that names them, such as a client's `on_log` handler, needs
  `#[expect(deprecated)]` to build without warnings.
- Over HTTP, every POST carries the `MCP-Protocol-Version` and `Mcp-Method`
  headers, and a `tools/call`, `resources/read`, or `prompts/get` POST also
  carries `Mcp-Name`, with the tool name, resource URI, or prompt name. A
  POST without a header it needs gets 400 Bad Request with the JSON-RPC
  error code -32020. The fastmcp-sdk client sends them for you.

## An older client

A client that speaks only an older revision starts with `initialize`. The
server refuses it with the JSON-RPC error code -32022, "Unsupported protocol
version", whose data lists the versions the server supports. Over HTTP the
response status is 200 OK, as for any JSON-RPC error in reply to an
`initialize` request, and the error arrives as one server-sent event:

```rust
use fastmcp::FastMCP;
use http_body_util::BodyExt;
use tower::ServiceExt;

#[tokio::main]
async fn main() {
    let service = FastMCP::new("notes").http_service().unwrap();
    let initialize = r#"{"jsonrpc":"2.0","id":1,"method":"initialize","params":{
        "protocolVersion":"2025-11-25","capabilities":{},
        "clientInfo":{"name":"old-client","version":"1.0.0"}}}"#;
    let request = http::Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .body(initialize.to_owned())
        .unwrap();

    let response = service.oneshot(request).await.unwrap();
    let status = response.status();
    let body = response.into_body().collect().await.unwrap().to_bytes();
    let body = String::from_utf8(body.to_vec()).unwrap();

    assert_eq!(status, http::StatusCode::OK);
    assert_eq!(
        body.trim(),
        r#"data: {"jsonrpc":"2.0","id":1,"error":{"code":-32022,"message":"Unsupported protocol version","data":{"requested":"2025-11-25","supported":["2026-07-28"]}}}"#
    );
}
```

Over stdio, the client gets the same JSON-RPC error in reply to its
`initialize` request, and the server's `run_stdio` returns an error because
the connection never opened. A client that closes standard input before
sending any request is not an error: `run_stdio` returns `Ok(())`. Either way the client cannot connect, and how
it reports that is up to the client.

A request that names an older version in its `_meta` gets the same -32022
error. Over HTTP, a POST without the `MCP-Protocol-Version` header gets 400
Bad Request with the JSON-RPC error code -32020.

## An older server

The fastmcp-sdk client opens every connection with `server/discover` and asks
for 2026-07-28 only; it never falls back to `initialize`.
`Client::connect` fails in one of two ways, depending on how much of the new
revision the server knows:

- A server that answers `server/discover` but supports only older versions
  makes `Client::connect` return `ClientError::UnsupportedProtocol`:

  ```text
  the server does not speak MCP 2026-07-28: ...
  ```

- A server that does not know `server/discover` at all answers it with a
  JSON-RPC error, and `Client::connect` returns `ClientError::Connect` with
  that error's text.

See [Client](client.md) for the rest of the client.
