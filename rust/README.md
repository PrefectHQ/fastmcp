# fastmcp-rs

[![CI](https://github.com/prefectlabs/fastmcp-rs/actions/workflows/ci.yml/badge.svg)](https://github.com/prefectlabs/fastmcp-rs/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

fastmcp-rs is a framework for building [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) servers and clients in Rust.  It is the Rust port of FastMCP, alongside
the [Python original](https://github.com/PrefectHQ/fastmcp), the
[TypeScript port](https://github.com/PrefectHQ/fastmcp-ts), and the
[Go port](https://github.com/prefectlabs/fastmcp-go), and it is built on
[rmcp](https://github.com/modelcontextprotocol/rust-sdk), the official MCP
Rust SDK.

> [!WARNING]
> fastmcp-rs is pre-release.  Its API can change in any release before
> 1.0.0, and it speaks only MCP protocol version 2026-07-28.

## Install

fastmcp-rs is not published to crates.io.  Add it from this repository,
along with tokio to run it and serde and schemars for the argument types
that tools take:

```toml
[dependencies]
fastmcp-rs = { git = "https://github.com/prefectlabs/fastmcp-rs" }
schemars = "1"
serde = { version = "1", features = ["derive"] }
serde_json = "1"
tokio = { version = "1", features = ["macros", "rt-multi-thread"] }
```

The package is named `fastmcp-rs` and its library is named `fastmcp`, so
code imports it with `use fastmcp::...`.  fastmcp-rs supports Rust 1.88 and
later.

## A tool from a function

A tool is a Rust function marked `#[tool]`.  Its doc comment tells the model
what the tool does, and its parameters become the input schema the client
sees.  fastmcp-rs checks each call's arguments against that schema before the
function runs, and the function stays an ordinary function that your own
code can call:

```rust
use fastmcp::{FastMCP, client::Client, tool, tools};
use serde_json::json;

/// Add two numbers.
#[tool]
fn add(
    /// The first addend.
    a: i64,
    /// The second addend.
    b: i64,
) -> i64 {
    a + b
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mcp = FastMCP::new("Calculator").tools(tools![add]);

    // A real client, connected to the server in memory.
    let client = Client::connect(&mcp).await?;
    let result = client.call_tool("add", json!({ "a": 2, "b": 3 })).await?;
    assert_eq!(result.data::<i64>()?, 5);
    client.close().await?;

    assert_eq!(add(2, 3), 5);
    Ok(())
}
```

To serve it, call `mcp.run().await` from `main`.  It serves stdio, which is
how a desktop MCP host starts a local server, or Streamable HTTP when
`FASTMCP_TRANSPORT=http` is set.
[examples/unit_converter.rs](examples/unit_converter.rs) is a complete
server with its tests, and [examples/kitchen_sink.rs](examples/kitchen_sink.rs)
uses every feature in one server.

## What is in the crate

- The server, `FastMCP`: tools, resources, resource templates, prompts,
  skills, logging, progress, elicitation, and MCP Apps pages, served over
  stdio or Streamable HTTP, or mounted in an axum router.
- `#[tool]`, `#[resource]`, and `#[prompt]`, which turn functions into
  components (the `macros` feature, on by default).
- `client::Client`, a client for any server that speaks MCP 2026-07-28, in
  memory, over a subprocess's stdio, or over Streamable HTTP (the `client`
  feature, on by default, and `http-client` for URLs).
- `skills::Skill`, Agent Skills that a server serves and a client reads back,
  file for file the same as Python FastMCP's.

## Documentation

The guide is in [docs/](docs/), starting with the
[quickstart](docs/quickstart.md); [docs/llms.txt](docs/llms.txt) indexes it
for coding agents.  Every Rust block in the guide is a complete program that
`cargo test --doc` compiles, and runs unless it starts a server.  The API
reference comes from the doc comments: build it with `just doc` or
`cargo doc --open`.  The [fastmcp-server](skills/fastmcp-server/SKILL.md)
skill teaches a coding agent to build MCP servers with FastMCP in Rust,
Python, or TypeScript.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) explains how to build, test, and check
your changes.  Report vulnerabilities as [SECURITY.md](SECURITY.md)
describes, not in a public issue.

## License

Apache-2.0.  See [LICENSE](LICENSE).
