#!/usr/bin/env bash
# Keep the merge separate from local coverage runs and any cached binaries.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

shards=(unit examples-a-n examples-rest tests-e-n tests-o-s tests-rest)
objects=()
for shard in "${shards[@]}"; do
    input="target/coverage/coverage-$shard"
    if ! (cd "$input" && sha256sum coverage.profdata *.covmap | cmp - checksums); then
        echo "Incomplete or corrupt coverage data for $shard" >&2
        exit 1
    fi

    # cargo-llvm-cov discovers profiles by workspace name. llvm-profdata
    # accepts indexed profiles as well as raw ones in that directory.
    cp "$input/coverage.profdata" "$tmp/${PWD##*/}-$shard.profraw"
    for map in "$input"/*.covmap; do
        objects+=(--object "$map")
    done
done
inputs=(target/coverage/coverage-*)
if ((${#inputs[@]} != ${#shards[@]})); then
    echo "Unexpected coverage shards: ${inputs[*]}" >&2
    exit 1
fi

CARGO_LLVM_COV_TARGET_DIR="$tmp" cargo llvm-cov report --locked "${objects[@]}" "$@"
