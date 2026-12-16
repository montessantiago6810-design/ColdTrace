#!/bin/sh
# Staging soak: registers a fresh simulated fleet through the API, then
# publishes one reading per device per interval in real time over MQTT for
# SOAK_DURATION ticks (default 1440 = 24 hours at 1m), with faults.
#
# Every start registers new devices (serial prefix SOAK<UTC time>), so a
# restarted worker never reuses credentials it no longer has. When the run
# ends the process idles instead of exiting, so the platform does not start
# another fleet; scale the worker to zero to stop it.
#
# With SOAK_REPEAT=true (the public demo's simulator) it registers a new
# fleet and runs again instead of idling, forever. After the nightly demo
# reset the old fleet's readings are dropped (its devices are gone) until the
# next cycle registers a fresh one, so keep SOAK_DURATION short there.
#
# Environment:
#   COLDTRACE_API_URL       API base URL (private network)
#   COLDTRACE_MQTT_URL      broker URL the devices publish to
#   COLDTRACE_SIM_PASSWORD  password of the device admin account
#   SOAK_ORG, SOAK_EMAIL    organization and device admin (demo defaults)
#   SOAK_DEVICES            fleet size (default 20)
#   SOAK_INTERVAL           measuring interval (default 1m)
#   SOAK_DURATION           readings per device (default 1440)
#   SOAK_FAULTS             extra simulator flags (default: mild faults)
#   SOAK_DIR                where the fleet file goes (default /tmp/coldtrace-soak)
#   SOAK_PREFIX             serial prefix before the UTC time (default SOAK)
#   SOAK_REPEAT             true: start a new fleet after each run (default false)
set -eu

: "${COLDTRACE_API_URL:?}" "${COLDTRACE_MQTT_URL:?}" "${COLDTRACE_SIM_PASSWORD:?}"
org=${SOAK_ORG:-nordic-pharma}
email=${SOAK_EMAIL:-devi@nordic-pharma.example}
devices=${SOAK_DEVICES:-20}
interval=${SOAK_INTERVAL:-1m}
ticks=${SOAK_DURATION:-1440}
faults=${SOAK_FAULTS:--duplicates 0.02 -reorder 0.02 -gaps 0.002 -skewed-devices 1}
dir=${SOAK_DIR:-/tmp/coldtrace-soak}
label=${SOAK_PREFIX:-SOAK}
repeat=${SOAK_REPEAT:-false}

case "$label" in
*[!A-Z0-9]* | "")
	echo "coldtrace-soak: SOAK_PREFIX must be upper-case letters and digits" >&2
	exit 1
	;;
esac
case "$repeat" in
true | false) ;;
*)
	echo "coldtrace-soak: SOAK_REPEAT must be true or false" >&2
	exit 1
	;;
esac

mkdir -p "$dir"
umask 077
fleet="$dir/fleet.json"

while :; do
	prefix="$label$(date -u +%Y%m%dT%H%M%S)"
	coldtrace-simulator register -api "$COLDTRACE_API_URL" -org "$org" -email "$email" \
		-devices "$devices" -prefix "$prefix" -fleet "$fleet"

	start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
	echo "coldtrace-soak: fleet $prefix ($devices devices) publishing from $start, $ticks ticks of $interval"
	# shellcheck disable=SC2086 # SOAK_FAULTS is a list of flags
	coldtrace-simulator run -fleet "$fleet" -mqtt "$COLDTRACE_MQTT_URL" -start "$start" \
		-interval "$interval" -tick-delay "$interval" -ticks "$ticks" -seed "$(date -u +%s)" $faults

	[ "$repeat" = true ] || break
	echo "coldtrace-soak: fleet $prefix finished; registering the next one"
done

echo "coldtrace-soak: fleet $prefix finished; idling (scale the worker to zero to stop)"
while :; do sleep 3600; done
