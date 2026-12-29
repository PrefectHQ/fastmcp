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

# These scenarios are not in what --requirements selects: the skills ones
# belong to an extension, and the custom-header one is not scored for
# 2026-07-28. Name each one so it is scored. The conformance server serves
# a skill and a tool with an x-mcp-header, so they check its skills/list,
# skills/get, SKILL.md resources, and Mcp-Param-* validation instead of
# skipping every check.
status=0
npx --yes "$suite" server --url "$url" --requirements 2026-07-28 --expected-failures "$expected" || status=1
for scenario in sep-2640-skills-directory sep-2640-skills-enumeration sep-2640-skills-manifest http-custom-header-server-validation; do
	npx --yes "$suite" server --url "$url" --scenario "$scenario" --expected-failures "$expected" || status=1
done
# The tasks extension's scenarios are not in --requirements either. Each
# one is named so it is scored, against expected failures of its own.
# The suite skips every check of tasks-status-notifications for now; it
# is named so that it counts once the suite checks it.
tasks_expected=$(dirname "$expected")/tasks-expected-failures.yml
for scenario in tasks-capability-negotiation tasks-lifecycle tasks-wire-fields tasks-request-state-removal tasks-mrtr-input tasks-request-headers tasks-dispatch-and-envelope tasks-required-task-error tasks-mrtr-composition tasks-status-notifications; do
	npx --yes "$suite" server --url "$url" --scenario "$scenario" --expected-failures "$tasks_expected" || status=1
done
exit "$status"
