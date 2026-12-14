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
# inside the compiler where coverage cannot reach them. Examples have their
# own client tests, and the conformance job runs the conformance binaries.
# Match whole directories so a worktree like python-examples still counts.
coverage_ignore := '(crates/fastmcp-rs-macros/src/lib\.rs|(^|/)examples/|(^|/)conformance/)'

# List the recipes.
default:
    @just --list

# Run every check that CI runs.
check: fmt-check lint crates test features doc deny spell actionlint msrv cov

# Format the code.
fmt:
    cargo fmt --all

# Fail if any file is not formatted.
fmt-check:
    cargo fmt --all --check

# Run clippy on every target, failing on any warning.
lint:
    cargo clippy --workspace --all-targets --all-features --locked -- -D warnings

# Run clippy on each package's library on its own, failing on any warning.
# `lint` builds the workspace at once, so each dependency gets the union of
# the features every package asks for; here each package's dependencies get
# only the features it asks for, which finds code that a feature leaves
# unused.
crates:
    cargo hack clippy --workspace --locked -- -D warnings

# The Redis store's tests use the Redis server that FASTMCP_TEST_REDIS_URL
# names, or one that scripts/with-redis.sh starts with docker, and skip
# without either.
# Run the tests with nextest, then the doctests, which nextest does not run.
test: nextest doctests

# Select targets before Cargo links them, so Windows can build them in parallel.
[positional-arguments]
nextest *targets='--all-targets':
    bash scripts/with-redis.sh cargo nextest run --workspace --all-features --locked "$@"

# Run the documentation examples.
doctests:
    cargo test --workspace --doc --all-features --locked

# With no Redis server, outside CI, the Redis tests skip, so the Redis store
# crate and the events crate's Redis log are left out of the gate, with a
# message; in CI that is an error.
# Measure line coverage, list any uncovered lines, and fail below the threshold.
cov:
    bash scripts/with-redis.sh {{ just_executable() }} _cov

_cov:
    #!/usr/bin/env bash
    set -euo pipefail
    ignore='{{ coverage_ignore }}'
    if [[ -z ${FASTMCP_TEST_REDIS_URL:-} ]]; then
        if [[ -n ${CI:-} ]]; then
            echo "just cov: CI needs FASTMCP_TEST_REDIS_URL or docker for the Redis store's tests" >&2
            exit 1
        fi
        echo "just cov: no Redis server, so crates/fastmcp-rs-store-redis and the events crate's Redis log are not gated" >&2
        ignore="${ignore%)}|crates/fastmcp-rs-store-redis/|crates/fastmcp-rs-events/src/redis_log\.rs)"
    fi
    cargo llvm-cov nextest --workspace --all-features --locked \
        --ignore-filename-regex "$ignore" \
        --fail-under-lines {{ coverage_min }} --show-missing-lines

# Run one CI shard and save its LLVM profile and coverage mappings.
[positional-arguments]
cov-shard shard +targets:
    #!/usr/bin/env bash
    set -euo pipefail
    export COVERAGE_SHARD=$1
    shift
    # Thousands of unit tests share a few binaries. Let LLVM merge their
    # counters into four files per binary instead of writing one per test.
    if [[ $COVERAGE_SHARD == unit ]]; then
        export LLVM_PROFILE_FILE_NAME="${PWD##*/}-%4m.profraw"
    fi
    export LLVM_COV="$PWD/scripts/coverage-shard.sh"
    export LLVM_PROFDATA="$(rustc --print target-libdir)/../bin/llvm-profdata"
    bash scripts/with-redis.sh cargo llvm-cov nextest --workspace --all-features --locked "$@"

# Merge all CI shards before checking line coverage.
cov-report:
    bash scripts/coverage-report.sh --ignore-filename-regex '{{ coverage_ignore }}' \
        --fail-under-lines {{ coverage_min }} --show-missing-lines

# Write an HTML coverage report to target/llvm-cov/html and open it.
cov-html:
    bash scripts/with-redis.sh cargo llvm-cov nextest --workspace --all-features --locked \
        --ignore-filename-regex '{{ coverage_ignore }}' --html --open

# Check the tests with default features and the library with each feature and pair.
features:
    # The workspace test run enables optional transports that local tests may lack.
    cargo check --package fastmcp-rs --tests --locked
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

# Run the MCP conformance suite's authorization server scenarios against
# fastmcp-rs-oauth's in-memory authorization server.  Needs Node and network
# access.
conformance-authorization:
    cargo test --package fastmcp-rs-oauth --test conformance_authorization \
        --all-features --locked -- --ignored

# Run the interop tests against Python FastMCP: skills in both directions,
# the manifest against `fastmcp inspect`,
# the client against a Python server that requires a token, the stores'
# golden files, file trees and Redis entries, event streams and Redis logs,
# golden auth and OpenAPI vectors, and the spans telemetry records. Needs uv and network
# access for the pinned Python dependencies and a Redis server for the stores.
interop:
    uv run --script interop/openapi_python.py
    cargo test -p fastmcp-rs-testserver --test proxy_python --locked -- --ignored
    cargo test -p fastmcp-rs-conformance --test tasks_python --locked -- --ignored
    cargo test --package fastmcp-rs --test interop_skills_python \
        --test interop_client_python --test interop_input_python \
        --test interop_composition_python --test interop_manifest_python \
        --all-features --locked -- --ignored
    bash scripts/with-redis.sh cargo test --package fastmcp-rs-store-encrypted \
        --package fastmcp-rs-store-redis --test interop_python --all-features --locked \
        -- --ignored
    cargo test --package fastmcp-rs-events --test interop_python --all-features --locked \
        -- --ignored
    bash scripts/with-redis.sh cargo test --package fastmcp-rs-events \
        --test interop_redis_python --all-features --locked -- --ignored
    cargo test --package fastmcp-rs-auth --test interop_python --all-features --locked \
        -- --ignored
    cargo test --package fastmcp-rs-oauth --test interop_python --all-features --locked \
        -- --ignored
    cargo test --package fastmcp-rs-otel --test interop_python --all-features --locked \
        -- --ignored
