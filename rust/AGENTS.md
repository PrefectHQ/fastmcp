# fastmcp-rs: project context

Rust port of [FastMCP](https://github.com/PrefectHQ/fastmcp), the framework for
building Model Context Protocol servers and clients.  The TypeScript port,
[fastmcp-ts](https://github.com/PrefectHQ/fastmcp-ts), is the other sibling.
The library is pre-release: 0.1.0 has servers with tools, resources,
templates, prompts, skills, elicitation, and MCP Apps pages, and a client,
all on [rmcp](https://github.com/modelcontextprotocol/rust-sdk) and all
speaking only MCP 2026-07-28.

## Layout

- `crates/fastmcp-rs/`: the main library.  The package is `fastmcp-rs` and
  the library is `fastmcp`, so code writes `use fastmcp::...`.  It re-exports
  the macros.
  Each component kind has a module (`tools/`, `resources/`, `prompts/`,
  `skills/`, `elicitation/`), next to `server/`, `client/`, and
  `transport/`.
- `crates/fastmcp-rs-macros/`: the procedural macros.  `src/lib.rs` holds
  only `#[proc_macro_attribute]` entry points; each calls an expansion
  function in its own module.
- `crates/fastmcp-rs-testserver/`: an unpublished server binary that the
  stdio and HTTP subprocess tests run.
- `crates/fastmcp-rs-renamed/`: an unpublished crate that depends on
  fastmcp-rs under another name, to prove the macros find the crate path.
- `examples/`: the unpublished `fastmcp-rs-examples` package.  Each example
  is an `[[example]]` target in `examples/Cargo.toml` with `test = true`, a
  `server()` function, and tests through the client; run one with
  `cargo run -p fastmcp-rs-examples --example <name>`.
- `docs/`: the user guide, flat Markdown pages indexed by `docs/llms.txt`.
  `crates/fastmcp-rs/src/doc_examples.rs` includes each page, so every
  `rust` block is a doctest: a complete program with its imports and no
  hidden lines, marked `no_run` when it starts a server.  A new page needs
  an item there and a line in `llms.txt`.
- `skills/fastmcp-server/`: the agent skill for library users, the Python
  repository's text with a Rust row.  `references/rust.md` is compiled the
  same way through `src/skill_examples.rs`, and `tests/skill_docs.rs` loads
  the directory with `Skill::from_directory`.

Shared package metadata, dependency versions, and lints live in the root
`Cargo.toml` under `[workspace.package]`, `[workspace.dependencies]`, and
`[workspace.lints]`.  A crate adds a dependency with `name.workspace = true`
after adding its version to `[workspace.dependencies]`.

## Build, test, and check

```bash
just check       # everything CI runs; run it before you hand work back
just fmt         # format
just lint        # clippy, warnings are errors
just test        # nextest, then doctests
just cov         # coverage, fails on any uncovered line
just features    # cargo hack check over every combination of features
just doc         # rustdoc, warnings are errors
just deny        # cargo-deny: licenses, advisories, bans, sources
just spell       # typos
just actionlint  # workflow lint
just msrv        # build with the rust-version in Cargo.toml
```

Each CI job in `.github/workflows/ci.yml` runs one of these recipes.  When
you add a check, add a recipe, call it from `check`, and add a CI job that
runs it.

## Conventions

- Write the failing test first.  Unit tests go in a `tests` module at the
  bottom of the file they test; tests of the public API go in the crate's
  `tests/` directory.  Doc examples are tests too, and `just test` runs them.
- A feature isn't done until it is documented: change the page in `docs/`
  that covers it, and `CHANGELOG.md`, in the same change.
- Line coverage stays at 100%.  Do not lower the threshold in the justfile
  or widen the coverage exclusions to get a change through.
- Test a macro through its expansion function, which takes and returns
  `proc_macro2::TokenStream`, and through a use from `crates/fastmcp-rs/tests/`.
- Silence a lint on the specific item with `#[expect(lint, reason = "...")]`.
  `#[allow]` and missing reasons are lint warnings.
- Unsafe code is forbidden.  Every public item needs a doc comment.
- Keep `fastmcp-rs` and `fastmcp-rs-macros` at the same version; the main
  crate pins the macros crate's exact version.
- `Cargo.lock` is committed.  Commands in the justfile pass `--locked`, so a
  dependency change must update the lock file in the same commit.
- The MSRV is `rust-version` in `Cargo.toml`.  Do not raise it without a
  reason recorded in `CHANGELOG.md`.

## Releases

Nothing is published to crates.io; users depend on the Git repository.
`.github/workflows/release.yml` runs release-plz and skips itself until a
`CARGO_REGISTRY_TOKEN` secret exists.  RELEASING.md has the details.
