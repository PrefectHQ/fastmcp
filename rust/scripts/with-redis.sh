#!/usr/bin/env bash
# Runs a command with FASTMCP_TEST_REDIS_URL naming a Redis server, for the
# Redis store's tests.
#
#   scripts/with-redis.sh <command> [<argument>...]
#
# When the variable is already set, as the CI jobs with a Redis service
# container set it, the command runs as it is.  Otherwise the script starts
# Redis in docker on a free loopback port, runs the command, and stops the
# container.  Without docker or with its daemon stopped, and in CI on macOS
# and Windows, whose runners cannot run Linux containers, the command runs
# without the variable: the Redis tests then skip and say so, except in CI
# on Linux, where they fail.
set -euo pipefail

# The image the CI service containers run, pinned to the same digest.
image=redis:8-alpine@sha256:2bde1a2433be5f310d1be735ac9024348caee9e03de84e20f17bc324d8c04177

if [[ -n ${FASTMCP_TEST_REDIS_URL:-} ]]; then
	exec "$@"
fi
if ! command -v docker >/dev/null || { [[ -n ${CI:-} ]] && [[ $(uname -s) != Linux ]]; }; then
	echo "with-redis: no docker here, so the Redis store's tests skip" >&2
	exec "$@"
fi
if ! docker info >/dev/null 2>&1; then
	echo "with-redis: the docker daemon is not running, so the Redis store's tests skip" >&2
	exec "$@"
fi

id=$(docker run --detach --rm --publish 127.0.0.1::6379 "$image")
trap 'docker stop "$id" >/dev/null' EXIT
# The port accepts connections before Redis answers, so wait for a PING, for
# up to 60 seconds.  macOS has no `timeout`, so the loop counts its tries.
tries=0
until docker exec "$id" redis-cli ping 2>/dev/null | grep -q PONG; do
	if ((++tries > 300)); then
		echo "with-redis: the Redis container did not answer within 60 seconds" >&2
		exit 1
	fi
	sleep 0.2
done
port=$(docker port "$id" 6379/tcp | head -n 1)
FASTMCP_TEST_REDIS_URL="redis://$port/0" "$@"
