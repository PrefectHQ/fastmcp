---
name: rust-tests
description: Reproduce bugs and write or run regression tests for FastMCP for Rust (`rust/`, the `fastmcp-sdk` crates).
---

# FastMCP for Rust tests

The Rust library lives in `rust/`, a Cargo workspace with its own tests and releases. Read `rust/AGENTS.md` for the design of the part you are testing and `rust/CONTRIBUTING.md` for the checks. The uv, pytest and Python release rules don't apply here.

## Setup

Run cargo and `just` from `rust/`. `rust/rust-toolchain.toml` pins the toolchain, and rustup installs it on the first cargo command. The minimum supported Rust version is in `rust/Cargo.toml`.

## Run tests

The library is the `fastmcp-sdk` package (its library is named `fastmcp`). Its integration tests are one file per domain in `crates/fastmcp-sdk/tests/`, such as `tools.rs` and `skills.rs`; each file is its own test target. Run the target you changed, not the workspace:

```bash
cd rust
cargo test --locked -p fastmcp-sdk --test tools
cargo test --locked -p fastmcp-sdk --test tools -- tool_errors_are_results
```

Unit tests sit in `#[cfg(test)]` modules next to the code; run them with `cargo test -p <package> --lib`. `just test` runs everything with nextest plus the doctests, and `just check` runs everything CI runs except conformance and interop. Coverage is gated at 100% of lines, so new code needs tests that reach it.

The Redis store's tests need Redis (`FASTMCP_TEST_REDIS_URL`) or docker. The Python interop tests are `#[ignore]`d and run with `just interop`, which needs uv.

To check a regression against unchanged code, run the new test on the base commit: it should fail for the reported reason there and pass with the fix. A test that doesn't compile on the base hasn't reproduced anything.

## Writing tests

- Extend the test file for the domain. `crates/fastmcp-sdk-testserver` is the server the subprocess tests run over stdio and HTTP.
- The port speaks only MCP 2026-07-28, statelessly. There is no older protocol era to test.
- Python FastMCP is the behavior reference (`rust/PARITY.md`). The interop tests check behavior against real Python servers and clients.
