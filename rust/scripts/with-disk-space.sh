#!/usr/bin/env bash
# Test binaries and the Cargo cache archive can fill the hosted runner's
# disk. Remove unused toolchains while Cargo starts compiling.
set -euo pipefail

if [[ ${RUNNER_ENVIRONMENT:-} != github-hosted || ${RUNNER_OS:-} != Linux ]]; then
    exec "$@"
fi

sudo rm -rf /usr/share/dotnet /usr/local/lib/android /opt/ghc /opt/hostedtoolcache/CodeQL &
cleanup=$!
status=0
"$@" || status=$?
wait "$cleanup"
exit "$status"
