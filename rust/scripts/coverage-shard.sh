#!/usr/bin/env bash
# cargo-llvm-cov calls this as LLVM_COV with its merged profile and every
# object it would report on. Ship just the mappings that LLVM reads from
# those objects. Linking the binaries again would defeat the split.
set -euo pipefail

llvm=$(dirname "$LLVM_PROFDATA")
if [[ $1 != report ]]; then
    exec "$llvm/llvm-cov" "$@"
fi

[[ $COVERAGE_SHARD =~ ^[a-z0-9-]+$ ]]
out="target/coverage/coverage-$COVERAGE_SHARD"
mkdir -p "$out"
rm -f "$out"/*.covmap "$out/checksums"

count=0
while (($#)); do
    case "$1" in
        -instr-profile=*) profile=${1#*=} ;;
        -object)
            shift
            # Empty libraries have test binaries without coverage sections.
            sections=$("$llvm/llvm-objdump" --section-headers "$1")
            if [[ $sections == *__llvm_covmap* ]]; then
                "$llvm/llvm-cov" convert-for-testing "$1" -o "$out/$((++count)).covmap"
            fi
            ;;
    esac
    shift
done
((count > 0))
cp "$profile" "$out/coverage.profdata"
cd "$out"
sha256sum coverage.profdata *.covmap > checksums
