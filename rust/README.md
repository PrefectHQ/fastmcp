# FastMCP for Rust

[![CI](https://github.com/PrefectHQ/fastmcp/actions/workflows/ci.yml/badge.svg)](https://github.com/PrefectHQ/fastmcp/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

FastMCP for Rust is a framework for building [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) servers and clients in Rust.  It is the Rust port of FastMCP, alongside
the [Python original](https://github.com/PrefectHQ/fastmcp), the
[TypeScript port](https://github.com/PrefectHQ/fastmcp/tree/main/ts), and the
[Go port](https://github.com/PrefectHQ/fastmcp/tree/main/go), and it is built on
[rmcp](https://github.com/modelcontextprotocol/rust-sdk), the official MCP
Rust SDK.

> [!WARNING]
> fastmcp-sdk is pre-release.  Its API can change in any release before
> 1.0.0, and it speaks only MCP protocol version 2026-07-28.

## Install

fastmcp-sdk is not published to crates.io, so add it from this repository,
along with tokio to run it, serde and schemars for the types that tools
take and return, and serde_json:

```sh
cargo add --git https://github.com/PrefectHQ/fastmcp fastmcp-sdk
cargo add tokio --features macros,rt-multi-thread
cargo add serde --features derive
cargo add schemars serde_json
```

The package is named `fastmcp-sdk` and its library is named `fastmcp`, so
code imports it with `use fastmcp::...`.  fastmcp-sdk supports Rust 1.99 and
later, and schemars must be version 1.

| Feature | Default | Adds |
| --- | --- | --- |
| `macros` | yes | `#[tool]`, `#[resource]`, and `#[prompt]` |
| `client` | yes | `client::Client`, in memory and over a program's stdio |
| `proxy` | no | [Serve another MCP server](docs/proxy.md) from a client, program or URL |
| `http-server` | yes | `run`, `run_http`, `serve_http`, `http_service`, `Context::http_headers`, and `Context::all_http_headers` |
| `http-client` | no | URL targets for the client, over reqwest with rustls |

To serve an existing HTTP API, use the [OpenAPI provider](docs/openapi.md)
from the `fastmcp-sdk-openapi` companion crate.

## A tool from a function

A tool is a Rust function marked `#[tool]`.  Its doc comment tells the model
what the tool does, and its parameters become the input schema the client
sees.  fastmcp-sdk checks each call's arguments against that schema before the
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

[Browse the runnable examples](examples/README.md) to find a server by topic
or by its Python FastMCP counterpart.

## What is in the crate

- The server, `FastMCP`: tools, resources, resource templates, prompts,
  skills, logging, progress, elicitation, and MCP Apps pages, served over
  stdio or Streamable HTTP, or mounted in an axum router.
- `#[tool]`, `#[resource]`, and `#[prompt]`, which turn functions into
  components.
- `client::Client`, a client for any server that speaks MCP 2026-07-28, in
  memory, over a program's stdio, or over Streamable HTTP.
- `skills::Skill`, Agent Skills that a server serves and a client reads
  back, file for file the same as Python FastMCP's, and
  `skills::SkillsDirectoryProvider`, which serves the skills in a directory.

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
your changes.  Report vulnerabilities as [SECURITY.md](https://github.com/PrefectHQ/fastmcp/blob/main/SECURITY.md)
describes, not in a public issue.

## License

Apache-2.0.  See [LICENSE](LICENSE).
