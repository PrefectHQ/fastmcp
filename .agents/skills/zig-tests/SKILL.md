---
name: zig-tests
description: Reproduce bugs and write or run regression tests for FastMCP for Zig (`zig/`, the `fastmcp` Zig package).
---

# FastMCP for Zig tests

The Zig library lives in `zig/` and is its own Zig package with its own tests and releases. Read `zig/AGENTS.md` for its design rules and `zig/docs/porting.md` for where the line sits between it and the `mcp` package it builds on. The uv, pytest and Python release rules don't apply here.

## Setup

Use the Zig version that `zig/build.zig.zon` names as `minimum_zig_version`. Run `zig build` from `zig/`. The first build fetches `mcp` (and, for property tests, `hegel`) by the URL and hash pinned in `build.zig.zon`.

## Run tests

Unit tests are `test` blocks in `src/`, and the protocol-level tests are in `src/tests.zig` and `src/catalog_tests.zig`. One command builds and runs them all, and it is quick:

```bash
cd zig
zig build test --summary all
zig fmt --check $(git ls-files '*.zig' '*.zon')
```

Property tests in `pbt/` need hegel and run with `zig build pbt -Dhegel`. `scripts/campaign` runs the longer campaigns in `pbt/campaigns.zon`.

To check a regression against unchanged code, run the new test on the base commit: it should fail for the reported reason there and pass with the fix. A test that fails to compile on the base hasn't reproduced anything.

## Writing tests

- Drive a server through `fastmcp.testing.Harness(Server)`, which speaks the real protocol in memory, rather than calling methods directly.
- The package speaks only MCP 2026-07-28. There is no older protocol era to test.
- Python FastMCP is the behavior reference. Keep the distinctions in `zig/AGENTS.md`: an unknown tool is a JSON-RPC error, a failed tool is `isError`.
- A schema the compiler can't build is a compile error by design; test that a type is rejected with a compile-error test only when the message matters.
