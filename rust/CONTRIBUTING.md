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
CI installs the versions pinned in `.github/workflows/ci.yml`.

## Checks

`just check` runs every check that CI runs, and each CI job runs one of the
recipes below, so a passing `just check` means a passing CI run on Linux.

| Recipe            | What it checks                                                     |
| ----------------- | ------------------------------------------------------------------ |
| `just fmt-check`  | Formatting, with rustfmt.  `just fmt` fixes it.                    |
| `just lint`       | Clippy on every target, with warnings as errors.                   |
| `just test`       | Tests with nextest, then the doctests, which nextest does not run. |
| `just features`   | Every combination of the crate's features builds, with cargo-hack. |
| `just doc`        | The API docs build with no rustdoc warnings.                       |
| `just deny`       | Dependency licenses, advisories, duplicate versions, and sources.  |
| `just spell`      | Spelling, with typos.                                              |
| `just actionlint` | The GitHub Actions workflows.                                      |
| `just msrv`       | The workspace builds with the minimum supported Rust version.      |
| `just cov`        | Line coverage is 100%.  `just cov-html` opens a report.            |

CI runs the tests on Linux, macOS, and Windows, and the other checks on Linux.

## Tests

Every change comes with tests, and every line must stay covered: `just cov`
fails when even one line is missed.  Nextest never retries a failed test, so
a flaky test fails CI until it is fixed.

Procedural macros run inside the compiler, where tests and coverage cannot
reach them.  Keep each `#[proc_macro_attribute]` in
`crates/fastmcp-rs-macros/src/lib.rs` a one-line call to an expansion
function that takes and returns `proc_macro2::TokenStream`, and unit-test the
expansion function.  The coverage run excludes that `lib.rs`.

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
`Cargo.toml`, currently 1.88, the first release with let chains in edition
2024.  The resolver reads `rust-version` and locks dependency versions that
support it.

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
