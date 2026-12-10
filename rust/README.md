# fastmcp-rs

[![CI](https://github.com/prefectlabs/fastmcp-rs/actions/workflows/ci.yml/badge.svg)](https://github.com/prefectlabs/fastmcp-rs/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

A Rust port of [FastMCP](https://github.com/PrefectHQ/fastmcp), the framework
for building [Model Context Protocol](https://modelcontextprotocol.io) servers
and clients, from the team at [Prefect](https://prefect.io).

> [!WARNING]
> fastmcp-rs is pre-release.  The library API is still being designed, the
> crate holds no MCP functionality yet, and anything in it can change without
> notice.

FastMCP also exists for other languages:

- Python: [PrefectHQ/fastmcp](https://github.com/PrefectHQ/fastmcp)
- TypeScript: [PrefectHQ/fastmcp-ts](https://github.com/PrefectHQ/fastmcp-ts)

## Installation

fastmcp-rs is not published to crates.io.  Add it from this repository:

```bash
cargo add --git https://github.com/prefectlabs/fastmcp-rs fastmcp-rs
```

or add the equivalent line to `Cargo.toml`:

```toml
[dependencies]
fastmcp-rs = { git = "https://github.com/prefectlabs/fastmcp-rs" }
```

The package is named `fastmcp-rs` and its library is named `fastmcp`, so
code imports it with `use fastmcp::...`.  fastmcp-rs supports Rust 1.88 and
later.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) covers the development setup and the checks
every change must pass.  Report security issues as described in
[SECURITY.md](SECURITY.md).

## License

Apache-2.0.  See [LICENSE](LICENSE).
