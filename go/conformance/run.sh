#!/usr/bin/env bash
# Runs the MCP conformance suite against the conformance server.
#
#   conformance/run.sh <server binary> <suite package> <expected failures>
#
# The server listens on a free port. Server.Run logs the URL it serves once
# the listener is open, so the script reads that line from the server's
# standard error instead of polling the port.
set -euo pipefail

server=$1
suite=$2
expected=$3

dir=$(mktemp -d)
mkfifo "$dir/stderr"
FASTMCP_TRANSPORT=http FASTMCP_PORT=0 "$server" 2>"$dir/stderr" &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; rm -rf "$dir"' EXIT
exec 3<"$dir/stderr"

url=
while IFS= read -r -t 30 line <&3; do
	echo "$line" >&2
	if [[ $line =~ url=([^[:space:]]+) ]]; then
		url=${BASH_REMATCH[1]}
		break
	fi
done
if [[ -z $url ]]; then
	echo "the conformance server did not report its URL within 30 seconds" >&2
	exit 1
fi

# Keep reading the server's log, so that a full pipe never blocks it.
cat <&3 >&2 &

# The 2026-07-28 requirements do not include the skills extension, so the
# suite scores it only when each scenario is named. The conformance server
# serves a skill, so these scenarios check its skills/list, skills/get, and
# SKILL.md resources instead of skipping every check.
status=0
npx --yes "$suite" server --url "$url" --requirements 2026-07-28 --expected-failures "$expected" || status=1
for scenario in sep-2640-skills-directory sep-2640-skills-enumeration sep-2640-skills-manifest; do
	npx --yes "$suite" server --url "$url" --scenario "$scenario" --expected-failures "$expected" || status=1
done
exit "$status"
