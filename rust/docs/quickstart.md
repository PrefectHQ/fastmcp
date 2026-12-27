---
title: Quickstart
description: Install fastmcp-sdk, write a server with one tool, test it, and run it.
---

An MCP server gives a model a set of operations it can call, content it can
read, and prompts it can use. fastmcp-sdk builds that server from ordinary
Rust functions: you write a function, mark it `#[tool]`, and fastmcp-sdk
derives the schema the client sees from the parameter types, deserializes
the arguments, and encodes the result. This page builds a server with one
tool, tests it, and runs it.

## Install

fastmcp-sdk needs Rust 1.99 or later. It is not published to crates.io, so
add it from the Git repository, along with the crates your own code uses:
tokio to run the server, serde and schemars to describe your types, and
serde_json for the tests.

```toml
[dependencies]
fastmcp-sdk = { git = "https://github.com/PrefectHQ/fastmcp" }
schemars = "1"
serde = { version = "1", features = ["derive"] }
serde_json = "1"
tokio = { version = "1", features = ["macros", "rt-multi-thread"] }
```

The package is named `fastmcp-sdk` and its library is named `fastmcp`, so
code imports it with `use fastmcp::...`. schemars must be version 1, the
version fastmcp-sdk generates schemas with.

The crate is pre-release, and its API can change in any release before
1.0.0. It speaks only MCP protocol version 2026-07-28;
[Protocol](protocol.md) explains what that means for the clients you
connect.

The default features are `macros`, `client`, and `http-server`. The client's
HTTP transport is the opt-in `http-client` feature;
[Client](client.md) says when you need it.

## Write a server

This program is the whole server, with its tests at the bottom. It is
`examples/unit_converter.rs` in the repository, so you can run it from a
checkout with `cargo run -p fastmcp-sdk-examples --example unit_converter`.

```rust no_run
use fastmcp::{FastMCP, Json, tool, tools, tools::ToolError};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};

/// A unit of length.
#[derive(Clone, Copy, Debug, PartialEq, Deserialize, Serialize, JsonSchema)]
#[serde(rename_all = "lowercase")]
enum Unit {
    Mm,
    Cm,
    M,
    Km,
    In,
    Ft,
    Mi,
}

impl Unit {
    /// The length of one of this unit, in metres.
    fn metres(self) -> f64 {
        match self {
            Unit::Mm => 0.001,
            Unit::Cm => 0.01,
            Unit::M => 1.0,
            Unit::Km => 1000.0,
            Unit::In => 0.0254,
            Unit::Ft => 0.3048,
            Unit::Mi => 1609.344,
        }
    }
}

/// A length in a unit.
#[derive(Debug, PartialEq, Deserialize, Serialize, JsonSchema)]
struct Length {
    value: f64,
    unit: Unit,
}

/// Convert a length from one unit to another.
#[tool(read_only)]
fn convert_length(
    /// The length to convert.
    value: f64,
    /// The unit of `value`.
    from: Unit,
    /// The unit to convert to.
    to: Unit,
) -> Result<Json<Length>, ToolError> {
    let converted = value * from.metres() / to.metres();
    // Rounding to nine significant digits makes 2 ft exactly 24 in, not the
    // 24.000000000000004 that f64 arithmetic gives.
    let rounded = format!("{converted:.8e}").parse()?;
    Ok(Json(Length {
        value: rounded,
        unit: to,
    }))
}

fn server() -> FastMCP {
    FastMCP::new("Unit converter")
        .instructions("Convert lengths between metric and imperial units.")
        .tools(tools![convert_length])
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    server().run().await
}

#[cfg(test)]
mod tests {
    use fastmcp::client::{Client, ClientError};
    use serde_json::json;

    use super::{Length, Unit, server};

    async fn convert(value: f64, from: &str, to: &str) -> Result<Length, ClientError> {
        let client = Client::connect(&server()).await?;
        let arguments = json!({ "value": value, "from": from, "to": to });
        let result = client.call_tool("convert_length", arguments).await;
        client.close().await?;
        result?.data()
    }

    #[tokio::test]
    async fn miles_to_kilometres() -> Result<(), ClientError> {
        let length = convert(1.0, "mi", "km").await?;

        assert_eq!(
            length,
            Length {
                value: 1.609_344,
                unit: Unit::Km
            }
        );
        Ok(())
    }

    #[tokio::test]
    async fn feet_to_inches_rounds_away_float_error() -> Result<(), ClientError> {
        let length = convert(2.0, "ft", "in").await?;

        assert_eq!(
            length,
            Length {
                value: 24.0,
                unit: Unit::In
            }
        );
        Ok(())
    }

    #[tokio::test]
    async fn an_unknown_unit_is_a_tool_error() {
        let error = convert(1.0, "cubit", "m").await.err();

        assert!(matches!(error, Some(ClientError::Tool(_))));
    }
}
```

Five things happen here:

- `#[tool]` turns `convert_length` into a tool named `convert_length`. Each
  parameter becomes a property of the input schema, and the `///` comment on
  a parameter describes it to the model. `Unit` derives `Deserialize` and
  `JsonSchema`, so the schema lists the seven units as an enum, and a call
  with any other unit fails before `convert_length` runs.
- The doc comment on the function is the tool's description, which tells
  the model when to call it. `read_only` marks the tool as one that changes
  nothing.
- `Json<Length>` is the tool's output. The client receives an output schema
  built from `Length`, the value as `structuredContent`, and the same value
  as JSON text for clients that read only text.
- `server()` builds the server and registers the tool with
  `tools![convert_length]`. `#[tool]` leaves the function as it was, so
  Rust code can still call `convert_length(2.0, Unit::Ft, Unit::In)`
  directly.
- `main` runs the server. With no configuration, `run` serves stdio, which
  is how a desktop MCP host starts a local server as a subprocess.

Keeping construction in `server()` lets the tests build the same server that
`main` runs.

## Test it

`Client::connect(&server())` connects a real client to the server in
memory, with no subprocess or port. The tests call the tool the way a client
would, and `data()` decodes the structured result into `Length`. A unit the
enum does not list comes back as `ClientError::Tool`, the error a model sees
and can correct.

Run the tests with `cargo test`; in the repository, that is:

```sh
cargo test -p fastmcp-sdk-examples --example unit_converter
```

[Testing](testing.md) covers the rest of testing a server, including running
one test over memory, stdio, and HTTP.

## Run it

With no configuration, `run` serves stdio. A host that launches local
servers runs the program and talks to it over standard input and output:

```sh
cargo build --release -p fastmcp-sdk-examples --example unit_converter
./target/release/examples/unit_converter
```

To serve Streamable HTTP instead, set `FASTMCP_TRANSPORT`. The server
listens on `127.0.0.1:8000` and answers at `/mcp`:

```sh
FASTMCP_TRANSPORT=http cargo run -p fastmcp-sdk-examples --example unit_converter
```

To look at the running server from a terminal, use a client that speaks
protocol version 2026-07-28, such as the Python FastMCP command line. The
MCP Inspector's current release, 2.18.0, speaks only the 2025 revisions,
and the server refuses it:

```sh
uvx --from 'fastmcp==4.2.8' fastmcp list http://127.0.0.1:8000/mcp
uvx --from 'fastmcp==4.2.8' fastmcp call http://127.0.0.1:8000/mcp \
    convert_length value=3 from=m to=ft
```

Over HTTP, `run` stops when the process receives Ctrl-C or SIGTERM, which
is how a container runtime stops a container. Each call in flight still
gets its result before the server exits. [Running](running.md) lists every environment variable
and option, and shows how to mount the server in an existing axum router.

## Next steps

- [Tools](tools.md): schemas, results, errors, and annotations.
- [Resources](resources.md) and [Prompts](prompts.md): the other two kinds
  of component.
- [Context](context.md) and [Elicitation](elicitation.md): logging,
  progress, and asking the user for input during a call.
- [Client](client.md): call any 2026-07-28 server from Rust.
- `examples/kitchen_sink.rs` in the repository uses every feature on these
  pages in one server.
