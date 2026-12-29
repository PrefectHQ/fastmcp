#!/usr/bin/env bash
# Runs the MCP conformance suite against the conformance server.
#
#   scripts/conformance.sh <server binary> <suite package> <expected failures>
#
# The server listens on a port the kernel picks.  It logs the URL it serves
# once the listener is open, so the script reads that line from the
# server's standard error instead of polling the port.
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
	if [[ $line =~ listening\ on\ (http://[^[:space:]]+) ]]; then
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

status=0
npx --yes "$suite" server --url "$url" --requirements 2026-07-28 --expected-failures "$expected" \
	--output-dir "$dir/results" || status=1

# The stateless scenario skips its subscription checks, and still passes,
# when the server does not advertise list changes or does not answer
# subscriptions/listen.  The server supports both, so a skipped check means
# a regression that the pass count would hide.
shopt -s nullglob
results=("$dir"/results/server-server-stateless-*/checks.json)
if ((${#results[@]} == 0)); then
	echo "no server-stateless results were written, so its skipped checks cannot be checked" >&2
	status=1
fi
for checks in "${results[@]}"; do
	if grep -q '"status": "SKIPPED"' "$checks"; then
		echo "server-stateless skipped checks that this server must pass:" >&2
		grep -B4 '"status": "SKIPPED"' "$checks" | grep '"id"' >&2
		status=1
	fi
done
# --requirements leaves extension scenarios unscored. Run each separately
# so a regression in any one of the task methods fails the job.
tasks_expected=$(dirname "$expected")/tasks-expected-failures.yml
for scenario in tasks-capability-negotiation tasks-lifecycle tasks-wire-fields \
    tasks-request-state-removal tasks-mrtr-input tasks-request-headers \
    tasks-dispatch-and-envelope tasks-required-task-error tasks-mrtr-composition \
    tasks-status-notifications; do
	npx --yes "$suite" server --url "$url" --scenario "$scenario" \
		--expected-failures "$tasks_expected" --output-dir "$dir/$scenario" || status=1
done
exit "$status"
