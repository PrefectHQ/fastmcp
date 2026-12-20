# fastmcp

DX layer over [mcp](https://tangled.org/zzstoatzz.io/mcp), modeled on python FastMCP (v4 is the
reference for behavior). the slim library implements the spec; this one
derives everything it can from zig types and gets out of the way.

- zig 0.17.1, std plus mcp and zschema. modern MCP only (2026-07-28), no legacy layers.
- Follow the dependency's [design rules](https://tangled.org/zzstoatzz.io/mcp/blob/main/AGENTS.md): request-local data in
  the request arena, documented ownership, propagate OOM, absence vs invalid
  input vs failure kept distinct (unknown tool = JSON-RPC error, failed tool =
  `isError`).
- schemas are built at compile time (`zschema.schemaOf`); a type it cannot
  describe is a compile error naming the type, never a runtime surprise.
- every feature lands with a test through `fastmcp.testing.Harness`, i.e. the
  real protocol.
- `zig build test --summary all`, `zig fmt --check $(git ls-files '*.zig' '*.zon')`
- `conformance-agent/` serves and observes the fixture of the cross-SDK suite in
  [PrefectHQ/fastmcp](https://github.com/PrefectHQ/fastmcp/tree/main/conformance).
  its driver starts `zig-out/bin/conformance-agent`. a new scenario there needs
  its observation here.
- `scripts/campaign run smoke --out <new dir>` runs the property campaigns in
  `pbt`, and `scripts/campaign calibrate calibration --out <new dir>` plants
  each bug in `pbt/mutants.zon`. A new one is caught before it lands.
- CI is `.github/workflows/zig-ci.yml` at the repo root; `zig-release.yml`
  publishes a `zig/vX.Y.Z` tag, which must match `.version` in `build.zig.zon`.
