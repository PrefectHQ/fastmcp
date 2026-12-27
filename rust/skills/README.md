# skills

Agent skills for people building with fastmcp-sdk.  Each directory is one
skill, with a `SKILL.md` that a coding agent reads and the files it links.

- [`fastmcp-server/`](fastmcp-server/SKILL.md): build, extend, or review an
  MCP server.  `SKILL.md` and the Python and TypeScript references are
  copies of the Python FastMCP repository's
  [`skills/fastmcp-server/`](https://github.com/PrefectHQ/fastmcp/tree/main/skills/fastmcp-server),
  with a row for Rust; [`references/rust.md`](fastmcp-server/references/rust.md)
  covers fastmcp-sdk.

The Rust blocks in `references/rust.md` compile and run as doctests, through
`crates/fastmcp-sdk/src/skill_examples.rs`, and
`crates/fastmcp-sdk/tests/skill_docs.rs` checks that `fastmcp-server` loads
as a valid skill.
