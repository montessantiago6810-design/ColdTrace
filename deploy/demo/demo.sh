#!/usr/bin/env bash
# Local demo (make demo): builds the Go binaries, runs the API, ingestor,
# evaluator and alerter against the database and broker in .env, registers a
# fresh simulated fleet through the API and publishes readings with faults
# (duplicates, reordering, gaps, a skewed clock, door openings). The same
# DEMO_SEED and DEMO_ARGS publish the same stream. The services keep running
# until Ctrl-C; open the dashboard with `make web` in another terminal.
#
# Every run registers new devices (serial prefix DEMO<UTC time>), so a rerun
# never needs credentials from an earlier one. Needs migrated and seeded
# demo data (make demo does both first) and COLDTRACE_DEMO_PASSWORD.
#
# Environment (defaults from the Makefile):
#   DEMO_DIR      binaries, logs and the fleet file (default .demo, git-ignored)
#   DEMO_DEVICES  fleet size
#   DEMO_ARGS     simulator flags (see `coldtrace-simulator run -h`)
#   GO, LDFLAGS   Go command and linker flags (the version stamp)
set -euo pipefail

: "${COLDTRACE_DEMO_PASSWORD:?set COLDTRACE_DEMO_PASSWORD (password of the demo accounts)}"
: "${COLDTRACE_MQTT_URL:?set COLDTRACE_MQTT_URL}"
dir=${DEMO_DIR:-.demo}
devices=${DEMO_DEVICES:-8}
args=${DEMO_ARGS:--ticks 180 -seed 2026}
go=${GO:-go}
addr=${COLDTRACE_HTTP_ADDR:-127.0.0.1:8080}
api="http://$addr"

mkdir -p "$dir/bin"
for cmd in api ingestor evaluator alerter simulator; do
	"$go" build -ldflags "${LDFLAGS:-}" -o "$dir/bin/coldtrace-$cmd" "./cmd/$cmd"
done

pids=()
stop() {
	trap - EXIT INT TERM
	if ((${#pids[@]})); then
		kill "${pids[@]}" 2>/dev/null || true
		wait "${pids[@]}" 2>/dev/null || true
	fi
}
trap stop EXIT INT TERM

for svc in api ingestor evaluator alerter; do
	"$dir/bin/coldtrace-$svc" >"$dir/$svc.log" 2>&1 &
	pids+=("$!")
done

for _ in $(seq 1 60); do
	if curl -fsS "$api/api/v1/health" >/dev/null 2>&1; then
		break
	fi
	for pid in "${pids[@]}"; do
		if ! kill -0 "$pid" 2>/dev/null; then
			echo "demo: a service stopped while starting; see $dir/*.log" >&2
			exit 1
		fi
	done
	sleep 0.5
done
curl -fsS "$api/api/v1/health" >/dev/null || { echo "demo: API not healthy at $api; see $dir/api.log" >&2; exit 1; }

prefix="DEMO$(date -u +%Y%m%dT%H%M%S)"
(umask 077 && "$dir/bin/coldtrace-simulator" register -api "$api" -devices "$devices" \
	-prefix "$prefix" -fleet "$dir/fleet.json")
# shellcheck disable=SC2086 # DEMO_ARGS is a list of flags
"$dir/bin/coldtrace-simulator" run -fleet "$dir/fleet.json" -mqtt "$COLDTRACE_MQTT_URL" $args

echo "demo: $devices devices ($prefix-*) published; API $api, logs in $dir/. Ctrl-C stops the services."
wait -n "${pids[@]}"
echo "demo: a service stopped; see $dir/*.log" >&2
exit 1
