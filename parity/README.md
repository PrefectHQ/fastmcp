# Parity across languages

FastMCP ships in Python and TypeScript from this repository, and has ports in
Rust, Go and Zig. [TABLE.md](TABLE.md) shows, feature by feature, where each
one matches Python FastMCP.

Python is the reference. A row is a Python FastMCP behavior, and a port gets ✅
when it behaves like Python, not merely when it meets the MCP spec. Where a port
differs from Python on purpose (for example, the Rust and Go ports serve only the
2026-07-28 revision), the cell is ⛔ with the reason in a note, so a gap and a
decision never look alike.

## Where each implementation lives

| Language | Path | Source |
| --- | --- | --- |
| Python | `fastmcp_slim/`, `fastmcp_*` | this repository |
| TypeScript | `ts/` | this repository |
| Rust | `rs/` | submodule, `prefectlabs/fastmcp-rs` (private) |
| Go | `go/` | submodule, `prefectlabs/fastmcp-go` (private) |
| Zig | `zig/` | submodule, `tangled.org/zzstoatzz.io/fastmzp` |

The submodules pin the commit the table was last checked against
([implementations.toml](implementations.toml) records the same commits). The Rust
and Go repositories are private until their authors import them here, so
`git submodule update --init` skips them without access. Nothing in CI checks
out submodules.

## Updating the table

Edit [features.toml](features.toml), then regenerate:

```bash
uv run python parity/render.py          # rewrite TABLE.md
uv run python parity/render.py --check  # fail if TABLE.md is stale
```

Each row names the Python module that defines the behavior. A cell other than
✅ should carry a note. When you bump a submodule, update its commit in
`implementations.toml` and recheck the rows its changes touch.

## Where the marks come from

The first pass (2026-12-14) was read from each implementation's own records,
not from running a shared suite:

- Rust and Go: each repository's `PARITY.md` ledger and conformance baseline at
  the pinned commit.
- TypeScript: the source and docs under `ts/`.
- Zig: the fastmzp source and its `docs/porting.md`.

❔ marks a cell nobody has checked yet. The next step is to make the marks
executable: one scenario set (the official conformance suite plus FastMCP's own
behaviors, such as result wrapping and lenient coercion) run against every
implementation's fixture server, with the table generated from the results.
