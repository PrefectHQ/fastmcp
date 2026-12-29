# fastmcp-sdk: project context

Rust port of [FastMCP](https://github.com/PrefectHQ/fastmcp), the framework for
building Model Context Protocol servers and clients.  The siblings are the
[TypeScript port](https://github.com/PrefectHQ/fastmcp/tree/main/ts) and the
[Go port](https://github.com/PrefectHQ/fastmcp/tree/main/go).  The library is
pre-release, at 0.1.0: servers with tools, resources, templates, prompts,
skills, elicitation, and MCP Apps pages, and a client, all on
[rmcp](https://github.com/modelcontextprotocol/rust-sdk) 3.13 and all
speaking only MCP 2026-07-28, statelessly.  rmcp's protocol types appear in
the API as `fastmcp::protocol`.

## Layout

- `crates/fastmcp-sdk/`: the library.  The package is `fastmcp-sdk` and the
  library is `fastmcp`, so code writes `use fastmcp::...`.  It re-exports
  the macros.  Each component kind has a module (`tools/`, `resources/`,
  `prompts/`, `skills/`, `elicitation/`), next to `server/`, `context/`,
  `extension/`, `client/`, and `transport/`.  `transport/` holds the stdio
  and HTTP serving, the Host and Origin guard, custom routes, and
  `transport/card/`, the Server Card types and their endpoint.
  `manifest/` lists a server's components as an anonymous caller sees them,
  for `FastMCP::manifest`.  A component module keeps its
  registry in `registry.rs` and the operations that answer its requests in
  `serve.rs`; `server/handler.rs` hands each request to them through
  `server/dispatch.rs` in one line.  Its `tests/` directory holds one file
  per domain, each testing through the in-memory client.
- `crates/fastmcp-sdk-tasks/`, `-auth/`, `-oauth/`, `-auth-providers/`,
  `-store-file/`, `-store-redis/`, `-store-encrypted/`, `-events/`,
  `-otel/`, `-openapi/`: the companion crates.  Each library is named
  `fastmcp_<name>`, such as `fastmcp_tasks`.
- `crates/fastmcp-sdk-jwt-backends/`: an unpublished crate that builds
  `jsonwebtoken` with both crypto backends on.
- `crates/fastmcp-sdk-macros/`: the procedural macros.  `src/lib.rs` holds
  only `#[proc_macro_attribute]` entry points; each calls an expansion
  function in its own module.
- `crates/fastmcp-sdk-testserver/`: an unpublished server.  `src/lib.rs`
  builds it and `src/main.rs` serves it.  `tests/matrix.rs` runs one
  scenario against it in memory, over stdio, and over HTTP, and the other
  tests cover signals and transport errors.
- `crates/fastmcp-sdk-renamed/`: an unpublished crate that depends on
  fastmcp-sdk under another name, to prove the macros find the crate path.
- `examples/`: the unpublished `fastmcp-sdk-examples` package.  Each example
  is an `[[example]]` target in `examples/Cargo.toml` with `test = true`, a
  `server()` function, and tests through the client; run one with
  `cargo run -p fastmcp-sdk-examples --example <name>`.
- `conformance/`: the unpublished server and client binaries that the MCP
  conformance suite runs against, and `expected-failures.yml`, which gives
  a reason for each scenario the server is expected to fail.
  `scripts/conformance.sh` runs the suite.  `conformance-agent` is the program
  that the cross-language suite in the repository's `conformance/` runs.
- `interop/skills_python.py`: the Python FastMCP peer for
  `crates/fastmcp-sdk/tests/interop_skills_python.rs`.
- `interop/manifest_python.py`: prints Python's `fastmcp inspect --format
  fastmcp` output for the server that
  `crates/fastmcp-sdk/tests/interop_manifest_python.rs` builds in Rust, and
  that test compares it with `FastMCP::manifest`.
  `interop/client_python_server.py` is the Python server for
  `crates/fastmcp-sdk/tests/interop_client_python.rs`.
- `docs/`: the user guide, flat Markdown pages indexed by `docs/llms.txt`.
  `crates/fastmcp-sdk/src/doc_examples.rs` includes each page and the
  README, so every `rust` block is a doctest: a complete program with its
  imports and no hidden lines, marked `no_run` when it starts a server.  A
  new page needs an item there and a line in `llms.txt`.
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
just check        # everything CI runs except conformance and interop
just fmt          # format
just fmt-check    # fail on unformatted code
just lint         # clippy, warnings are errors
just test         # nextest, then doctests
just cov          # coverage, fails on any uncovered line
just cov-html     # coverage report in a browser
just features     # default-feature tests, then library features alone and in pairs
just doc          # rustdoc, warnings are errors
just deny         # cargo-deny: licenses, advisories, bans, sources
just spell        # typos
just msrv         # build with the rust-version in Cargo.toml
just conformance  # the MCP conformance suite; needs Node and network
just interop      # skills round trip with Python FastMCP; needs uv and network
```

Run `just check` before you hand work back, and `just conformance` or
`just interop` when you change protocol behavior or skills.  Each CI job in
`../.github/workflows/rust-ci.yml` runs one of these recipes.  When you add a
check, add a recipe, call it from `check` unless it needs the network, and
add a CI job that runs it.

## Conventions

- Write the failing test first.  Unit tests go in a `tests` module at the
  bottom of the file they test; tests of the public API go in the crate's
  `tests/` directory.  Doc examples are tests too, and `just test` runs them.
- A feature isn't done until it is documented: change the page in `docs/`
  that covers it, `skills/fastmcp-server/references/rust.md` if it
  mentions the feature, and `CHANGELOG.md`, in the same change.
- Line coverage stays at 100%.  Do not lower the threshold in the justfile
  or widen `coverage_ignore` to get a change through.  CONTRIBUTING.md lists
  the rules that keep every line reachable.
- Test a macro through its expansion function, which takes and returns
  `proc_macro2::TokenStream`, and through a use from `crates/fastmcp-sdk/tests/`.
- Silence a lint on the specific item with `#[expect(lint, reason = "...")]`.
  `#[allow]` and missing reasons are lint warnings.
- Unsafe code is forbidden.  Every public item needs a doc comment.
- A hidden, disabled or auth-hidden component answers exactly like an unknown
  one on every path: calls, gets, reads, completion, header checks,
  list-changed notifications, tasks, mounts and transforms.
- Keep `fastmcp-sdk` and `fastmcp-sdk-macros` at the same version; the main
  crate pins the macros crate's exact version.
- `Cargo.lock` is committed.  Commands in the justfile pass `--locked`, so a
  dependency change must update the lock file in the same commit.
- The MSRV is `rust-version` in `Cargo.toml`.  Do not raise it without a
  reason recorded in `CHANGELOG.md`.

## Releases

Nothing is published to crates.io; users depend on the Git repository.
`../.github/workflows/rust-release.yml` runs release-plz and skips itself until a
`CARGO_REGISTRY_TOKEN` secret exists.  RELEASING.md has the details.
