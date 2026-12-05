#!/usr/bin/env bash
# Runs the Art-Net contract test packages (dmx, fade, effects) against a running lacylights-go
# server, and fails unless every test really ran. `make test-artnet` calls this script.
#
# Usage: run-artnet-contracts.sh <package>...
#
# Environment:
#   GRAPHQL_ENDPOINT    server GraphQL URL (default http://localhost:4001/graphql)
#   ARTNET_LISTEN_PORT  UDP port the tests listen on for Art-Net (default 6454)
#   GO                  go command to run (default go)
#   ARTNET_TEST_LOG     file that keeps a copy of go test's output (default artnet-contracts.log)
#
# Safety: before running anything, the script asks the server's systemInfo and refuses to run
# unless Art-Net is on and the server broadcasts to 127.0.0.1, so the tests never make a server
# send DMX onto a real network.
#
# Why a skipped test fails the run: every Art-Net test skips, rather than fails, when Art-Net is
# off, when its receiver cannot bind, or when no frames arrive. Without this rule a run could pass
# while testing nothing. For the same reason the run fails if no test passed.
set -euo pipefail

if [ "$#" -eq 0 ]; then
	echo "usage: run-artnet-contracts.sh <package>..." >&2
	exit 2
fi

GRAPHQL_ENDPOINT="${GRAPHQL_ENDPOINT:-http://localhost:4001/graphql}"
ARTNET_LISTEN_PORT="${ARTNET_LISTEN_PORT:-6454}"
GO="${GO:-go}"
ARTNET_TEST_LOG="${ARTNET_TEST_LOG:-artnet-contracts.log}"

# --- Preflight: the server must have Art-Net on and broadcast only to 127.0.0.1. ---
query='{"query":"{ systemInfo { artnetEnabled artnetBroadcastAddress } }"}'
if ! body=$(curl -sS --max-time 10 -X POST -H 'Content-Type: application/json' \
	-d "$query" "$GRAPHQL_ENDPOINT"); then
	echo "artnet preflight: cannot reach $GRAPHQL_ENDPOINT" >&2
	exit 2
fi

if ! jq -e '.data.systemInfo.artnetEnabled == true
	and .data.systemInfo.artnetBroadcastAddress == "127.0.0.1"' >/dev/null 2>&1 <<<"$body"; then
	# The body may not be JSON at all (for example an HTML error page). Guard these reads so a jq
	# parse error cannot end the script, under set -e, before the FAILED message is printed.
	enabled=$(jq -r '.data.systemInfo.artnetEnabled' 2>/dev/null <<<"$body" || echo '?')
	broadcast=$(jq -r '.data.systemInfo.artnetBroadcastAddress' 2>/dev/null <<<"$body" || echo '?')
	echo "artnet preflight: FAILED: server reports artnetEnabled=${enabled:-?} artnetBroadcastAddress=${broadcast:-?}; need artnetEnabled=true and artnetBroadcastAddress=127.0.0.1" >&2
	exit 2
fi
echo "artnet preflight: OK (artnetEnabled=true, artnetBroadcastAddress=127.0.0.1)"

# --- Run the tests. ---
# Clear skip switches a caller may have left set, so every Art-Net test really runs.
unset SKIP_FADE_TESTS SKIP_DMX_TESTS SKIP_EFFECT_TESTS
# ARTNET_BROADCAST=127.0.0.1 makes the tests' receiver bind to 127.0.0.1:<port>.
export GRAPHQL_ENDPOINT ARTNET_LISTEN_PORT
export ARTNET_BROADCAST=127.0.0.1

# Under pipefail the pipeline fails if go test fails, even though tee succeeds.
status=0
"$GO" test -v -count=1 -p 1 -timeout 20m "$@" 2>&1 | tee "$ARTNET_TEST_LOG" || status=$?

# --- Every test must run: no skips, and at least one pass. ---
skips=$(grep -c -E -- '--- SKIP' "$ARTNET_TEST_LOG" 2>/dev/null || true)
if [ "${skips:-0}" -gt 0 ]; then
	echo "artnet contracts: FAILED: $skips test(s) skipped; every Art-Net test must run" >&2
	grep -E -- '--- SKIP' "$ARTNET_TEST_LOG" >&2 || true
	exit 1
fi
if ! grep -q -E -- '--- PASS' "$ARTNET_TEST_LOG" 2>/dev/null; then
	echo "artnet contracts: FAILED: no tests passed" >&2
	exit 1
fi

exit "$status"
