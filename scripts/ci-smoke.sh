#!/usr/bin/env bash
set -euo pipefail

binary=${1:-./atrt}
gtfs=${2:-internal/match/testdata/rt116/gtfs-2026-12-11.zip}
state=$(mktemp -d)
port=$(python3 - <<'PY'
import socket

with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    print(sock.getsockname()[1])
PY
)
pid=""
cleanup() {
	if [[ -n "$pid" ]]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -rf "$state"
}
trap cleanup EXIT

"$binary" serve \
	--listen "127.0.0.1:$port" \
	--metrics-listen "" \
	--state "$state" \
	--gtfs "$gtfs" \
	--telematics-url http://127.0.0.1:9 \
	--release-check=24h \
	>"$state/server.log" 2>&1 &
pid=$!

base="http://127.0.0.1:$port"
for _ in $(seq 1 100); do
	if curl --fail --silent --show-error --max-time 1 "$base/v1/status" >"$state/status.json"; then
		break
	fi
	sleep 0.1
done
test -s "$state/status.json" || {
	echo "server did not become ready" >&2
	cat "$state/server.log" >&2
	exit 1
}

curl --fail --silent --show-error "$base/static/v1/lines.json" >"$state/lines.json"
curl --fail --silent --show-error "$base/v2/lines" >"$state/v2-lines.json"

python3 - "$state/status.json" "$state/lines.json" "$state/v2-lines.json" <<'PY'
import json
import re
import sys

status, lines, v2 = (json.load(open(path, encoding="utf-8")) for path in sys.argv[1:])
assert status.get("ok") is True
assert re.fullmatch(r"[0-9a-f]{40}", status.get("rev", ""))
assert isinstance(status.get("contract_rev"), int) and status["contract_rev"] > 0
assert status.get("gtfs_version")
assert lines.get("gtfs_version") == status["gtfs_version"]
assert isinstance(lines.get("lines"), list) and lines["lines"]
assert isinstance(v2.get("lines"), list) and v2["lines"]
PY

# A second boot must read the same state and serve the same static version.
kill "$pid"
wait "$pid" 2>/dev/null || true
pid=""
"$binary" serve \
	--listen "127.0.0.1:$port" \
	--metrics-listen "" \
	--state "$state" \
	--gtfs "$gtfs" \
	--telematics-url http://127.0.0.1:9 \
	--release-check=24h \
	>"$state/server-restart.log" 2>&1 &
pid=$!
for _ in $(seq 1 100); do
	if curl --fail --silent --show-error --max-time 1 "$base/v1/status" >"$state/restart-status.json"; then
		break
	fi
	sleep 0.1
done
test -s "$state/restart-status.json"
curl --fail --silent --show-error "$base/static/v1/lines.json" >"$state/restart-lines.json"
python3 - "$state/status.json" "$state/restart-status.json" "$state/lines.json" "$state/restart-lines.json" <<'PY'
import json
import sys

status, restart_status, lines, restart_lines = (json.load(open(path, encoding="utf-8")) for path in sys.argv[1:])
assert restart_status["gtfs_version"] == status["gtfs_version"]
assert restart_lines["gtfs_version"] == lines["gtfs_version"]
assert restart_lines["lines"] == lines["lines"]
PY
