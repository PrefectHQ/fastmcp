# Every CI job runs one of these recipes.  `just check` runs all of them
# except `conformance` and `interop`, which need Node, uv, and network
# access, so `just check` passing locally means the other CI jobs pass too.
# Run `just` to list the recipes.

set shell := ["bash", "-euo", "pipefail", "-c"]

# The MCP conformance suite that `just conformance` runs with npx.
# renovate: datasource=npm depName=@modelcontextprotocol/conformance
conformance_version := "0.2.0-alpha.12"

# The minimum line coverage, in percent, that `just cov` accepts.
# cargo-llvm-cov compares the unrounded percentage, so one missed line fails.
coverage_min := "100"

# The macros crate's lib.rs holds only proc_macro entry points, which run
# inside the compiler where coverage cannot reach them; examples are
# documentation and are built, not run; conformance/ holds the binaries that
# the conformance job runs against the external suite.
coverage_ignore := '(crates/fastmcp-rs-macros/src/lib\.rs|examples/|conformance/)'

# List the recipes.
default:
    @just --list

# Run every check that CI runs.
check: fmt-check lint test features doc deny spell actionlint msrv cov

# Format the code.
fmt:
    cargo fmt --all

# Fail if any file is not formatted.
fmt-check:
    cargo fmt --all --check

# Run clippy on every target, failing on any warning.
lint:
    cargo clippy --workspace --all-targets --all-features --locked -- -D warnings

# Run the tests with nextest, then the doctests, which nextest does not run.
test:
    cargo nextest run --workspace --all-targets --all-features --locked
    cargo test --workspace --doc --all-features --locked

# Measure line coverage, list any uncovered lines, and fail below the threshold.
cov:
    cargo llvm-cov nextest --workspace --all-features --locked \
        --ignore-filename-regex '{{ coverage_ignore }}' \
        --fail-under-lines {{ coverage_min }} --show-missing-lines

# Write an HTML coverage report to target/llvm-cov/html and open it.
cov-html:
    cargo llvm-cov nextest --workspace --all-features --locked \
        --ignore-filename-regex '{{ coverage_ignore }}' --html --open

# Check that fastmcp-rs builds with each feature alone and with every pair
# of features.  The full powerset grows twice as long with each feature.
features:
    cargo hack check --package fastmcp-rs --feature-powerset --depth 2 --locked

# Build the API docs, failing on any rustdoc warning.
doc:
    RUSTDOCFLAGS='-D warnings' cargo doc --workspace --all-features --no-deps --locked

# Check dependency licenses, advisories, bans, and sources.
deny:
    cargo deny --all-features --locked check

# Check spelling in code and docs.
spell:
    typos

# Lint the GitHub Actions workflows.
actionlint:
    actionlint

# Build the workspace with the minimum supported Rust version from Cargo.toml.
msrv:
    #!/usr/bin/env bash
    set -euo pipefail
    msrv=$(sed -n 's/^rust-version = "\(.*\)"$/\1/p' Cargo.toml)
    rustup toolchain install "$msrv" --profile minimal --no-self-update
    cargo +"$msrv" check --workspace --all-targets --all-features --locked

# Run the MCP conformance suite for 2026-07-28 against the conformance
# server, allowing the failures in conformance/expected-failures.yml.  Needs
# Node and network access.
conformance:
    cargo build --package fastmcp-rs-conformance --bin server --locked
    scripts/conformance.sh "${CARGO_TARGET_DIR:-target}/debug/server" \
        @modelcontextprotocol/conformance@{{ conformance_version }} \
        conformance/expected-failures.yml

# Run the skills interop tests against Python FastMCP, in both directions.
# Needs uv and network access: uv installs the FastMCP version pinned in
# interop/skills_python.py.
interop:
    cargo test --package fastmcp-rs --test interop_skills_python --all-features --locked \
        -- --ignored
