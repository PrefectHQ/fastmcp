# Contributing to fastmcp-rs

fastmcp-rs is pre-release, and its API can change in any release before
1.0.0.  Before you start on a change larger than a bug fix, open an issue so
we can agree on the approach.

## Setup

You need [rustup](https://rustup.rs) and [just](https://just.systems).
Run `rustup toolchain install` in the repository root to install the
toolchain pinned in `rust-toolchain.toml`, with clippy, rustfmt, and
llvm-tools.

The checks use these cargo tools:

```bash
cargo install --locked cargo-nextest cargo-llvm-cov cargo-deny cargo-hack typos-cli
```

and [actionlint](https://github.com/rhysd/actionlint) for the workflow files.
CI installs the versions pinned in `.github/workflows/ci.yml`.  The
conformance suite needs [Node.js](https://nodejs.org) with `npx`, and the
interop tests need [uv](https://docs.astral.sh/uv/).

## Layout

- `crates/fastmcp-rs/`: the library, whose package is `fastmcp-rs` and
  whose library is `fastmcp`.  Its `tests/` directory has one file per
  domain, such as `tools.rs` and `skills.rs`.
- `crates/fastmcp-rs-macros/`: `#[tool]`, `#[resource]`, and `#[prompt]`.
- `crates/fastmcp-rs-testserver/`: an unpublished server that the
  subprocess tests run over stdio and HTTP.
- `crates/fastmcp-rs-renamed/`: an unpublished crate that uses the macros
  through a renamed dependency.
- `examples/`: the `kitchen_sink` and `unit_converter` example servers,
  with their tests.
- `conformance/` and `interop/`: the servers and fixtures for the two
  checks in [Conformance and interop](#conformance-and-interop).
- `docs/` and `skills/fastmcp-server/`: the user guide and the agent skill.

## Checks

`just check` runs every check that CI runs except conformance and interop.
`just` with no arguments lists the recipes.

| Recipe             | What it checks                                                        |
| ------------------ | --------------------------------------------------------------------- |
| `just fmt-check`   | Formatting, with rustfmt.  `just fmt` fixes it.                       |
| `just lint`        | Clippy on every target, with warnings as errors.                      |
| `just crates`      | Clippy on each package with its own dependency features.               |
| `just test`        | Tests with nextest, then the doctests, which nextest does not run.    |
| `just features`    | Default-feature tests compile, as do single features and pairs.       |
| `just doc`         | The API docs build with no rustdoc warnings.                          |
| `just deny`        | Dependency licenses, advisories, duplicate versions, and sources.     |
| `just spell`       | Spelling, with typos.                                                 |
| `just actionlint`  | The GitHub Actions workflows.                                         |
| `just msrv`        | The workspace builds with the minimum supported Rust version.         |
| `just cov`         | Line coverage is 100%.  `just cov-html` opens a report.               |
| `just conformance` | The MCP conformance suite passes, apart from the expected failures.   |
| `just interop`     | Skills round-trip with, and the client works against, Python FastMCP. |

CI runs the tests on Linux, macOS, and Windows, and the other checks on Linux.
Linux and Windows split the Cargo targets before linking.  One job runs
the library, binary, and benchmark tests, two run examples, and three run
integration tests.  Doctests run separately.  To reproduce one job, run
`just doctests` or pass the job's `targets` from `.github/workflows/ci.yml`
to `just nextest`, for example `just nextest --test='[e-n]*'`.  Use
`just test` for the full suite, as CI does on macOS.

## Conformance and interop

These two checks need tools outside Rust and network access, so
`just check` leaves them out.  CI runs each as its own job.  Run them when
you change protocol behavior or skills.

`just conformance` builds the server in `conformance/src/bin/server.rs` and
runs the official
[MCP conformance suite](https://github.com/modelcontextprotocol/conformance)
against it with `scripts/conformance.sh`, scoring only the scenarios that
protocol version 2026-07-28 requires.  npx downloads the suite at the
version pinned as `conformance_version` in the justfile.
`conformance/expected-failures.yml` lists each scenario the server is
expected to fail, with the reason.  The suite fails the run when a listed
scenario passes, so when you add the API a scenario needs, remove its entry
in the same change.  The conformance server uses only the fastmcp-rs API.

`just interop` runs the ignored tests in
`crates/fastmcp-rs/tests/interop_skills_python.rs`.  They check that
fastmcp-rs and Python FastMCP read each other's skills byte for byte, in
both directions.  The tests in
`crates/fastmcp-rs/tests/interop_client_python.rs` connect the Rust client
to a Python FastMCP server that requires a bearer token and asks the client
for sampling, elicitation, and roots.  uv installs the Python FastMCP
version pinned in `interop/skills_python.py` and
`interop/client_python_server.py`.

## Tests

Every change comes with tests.  Write the failing test first, then the code
that passes it.  Test through the public API where you can: the in-memory
client, `Client::connect(&server)`, runs a real client against a server
with no process or port.  Prefer rstest `#[case]` tables over loops, and
real values over mocks.  No test sleeps or binds a fixed port; a socket
test binds port 0.  Nextest never retries a failed test, so a flaky test
fails CI until it is fixed.

Procedural macros run inside the compiler, where tests and coverage cannot
reach them.  Keep each `#[proc_macro_attribute]` in
`crates/fastmcp-rs-macros/src/lib.rs` a one-line call to an expansion
function that takes and returns `proc_macro2::TokenStream`, and unit-test the
expansion function.

## Coverage

CI runs `just cov-shard` on Linux for each of the six nextest groups.
Each job uploads an LLVM profile and the coverage mappings from its test
binaries.  `just cov-report` requires all six artifacts and checks line
coverage across the whole workspace.  The artifacts expire after two days.
If they have expired, rerun all jobs to regenerate them.  Run `just cov`
locally to check the same targets in one pass.

To reproduce the merge on Linux, use the pinned `cargo-llvm-cov` from
`.github/workflows/ci.yml` for its `--object` support. Run `just cov-shard`
with each shard's name and targets, for example
`just cov-shard unit --lib --bins --benches`. Then run `just cov-report`
to check the six profiles in `target/coverage/`.

`just cov` fails when even one line is missed, and its threshold stays at
100%.  The only exclusions are whole files, in the justfile's
`coverage_ignore`: the macros crate's `lib.rs`, `examples/`, and
`conformance/`.  There is no way to exclude a single line, so do not widen
`coverage_ignore` to get a change through.  The gate can fail while its
list of uncovered lines is empty, because it also counts functions and
closures that never ran.  These rules keep every line reachable:

1. A closure that never runs is a missed line, even when the rest of its
   line ran.  `.map_err(|e| ..)`, `.ok_or_else(|| ..)`, and `.then(|| ..)`
   on a path no test takes all count.  Convert errors with `?` and a `From`
   impl, pass a named function that a test does reach
   (`.map_err(connect_error)`), use `then_some(..)`, or pass a function item
   such as `drop` instead of `|_| {}`.
2. Lines after a `?` count only when some test gets past it.  When the
   success path cannot run in the build that runs the function, keep the
   code that follows the `?` on the `?`'s own line, within rustfmt's width,
   or in a small `macro_rules!` whose arms stay on the calling line.
3. The library's unit tests and its integration tests compile it
   separately, and coverage does not add the two builds together for a
   function.  If a function's unit tests run it, they must cover every line
   of it; an integration test does not fill the gaps.  A table of cases in
   the file's `tests` module is the usual way.
4. One instantiation of a generic function must cover all of it.  Move a
   branch that does not depend on the type parameter into a non-generic
   helper that takes the computed value.
5. A `tracing` line counts only when a subscriber is installed.  Unit tests
   capture events with `server::logs::Logs::capture()` and assert the
   message.  Keep each `tracing::warn!(..)` on one line.
6. A handler that a test registers must run.  A tool registered and never
   called, or a test-only `ServerHandler` method, is a missed function.

A child process writes its coverage profile only when it exits normally.
The testserver returns from `main` when its standard input closes, so a
test that starts it over stdio ends with `client.close().await`, and a test
that starts it over HTTP closes its standard input and waits for it to
exit.  Dropping a stdio client kills the server and loses its profile.

## Documentation

A feature isn't done until it is documented.  The guide in `docs/` has one
page per topic, and `docs/llms.txt` lists every page.  Every `rust` block on
those pages, in the README, and in
`skills/fastmcp-server/references/rust.md` is a doctest, because
`crates/fastmcp-rs/src/doc_examples.rs` and `src/skill_examples.rs` include
the files.  Write each block as a complete program: its imports, a `main`,
and no hidden lines, so a reader can copy it whole.  A block that runs a
client against the server in memory runs in `just test`; mark a block
`no_run` (as `` ```rust no_run ``, with a space, so GitHub still highlights
it) when it starts a server or a subprocess.  Tag every other block with its
language, because rustdoc compiles an untagged block as Rust.

Public items need doc comments, which `just doc` builds with warnings as
errors.

## Lints

The workspace lints in `Cargo.toml` apply to every crate: unsafe code is
forbidden, public items need docs, and clippy's pedantic group is on.  When a
lint is wrong for a specific item, silence it on that item with
`#[expect(lint, reason = "...")]`.  `#[allow]` and attributes without a reason
are lint warnings.

## Minimum supported Rust version

The minimum supported Rust version (MSRV) is the `rust-version` in
`Cargo.toml`, currently 1.99, which docket-rs needs; fastmcp-rs-tasks
builds on it.  Every crate in the workspace shares the one MSRV, so CI
checks it in one job.  The resolver reads `rust-version` and locks
dependency versions that support it.

Raise the MSRV when a language feature or a dependency needs it, not just to
follow new releases.  A raise is a breaking change for users on older
compilers, so record it in the changelog.

## Commits and pull requests

Write the commit subject as one line saying what changed, then a blank line
and a short paragraph on why.  release-plz builds `CHANGELOG.md` from these
commits.  A pull request is usually one commit, with the commit message as
its description.

## Releases

[RELEASING.md](RELEASING.md) describes how releases work.
