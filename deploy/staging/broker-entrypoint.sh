#!/bin/sh
# Starts the staging broker. On the first start of an empty disk it creates
# the dynamic security file with the admin account from MQTT_ADMIN_USERNAME /
# MQTT_ADMIN_PASSWORD (as the mosquitto-init service does in compose.yaml).
# Later starts keep the file: device clients and roles live there, and the
# admin password is changed on the running broker (see the rotation runbook in
# docs/operations/staging.md), not by redeploying.
set -eu

data=${MOSQUITTO_DATA_DIR:-/mosquitto/data}
conf=${MOSQUITTO_CONF:-/mosquitto/config/mosquitto.conf}
owner=${MOSQUITTO_OWNER-mosquitto:mosquitto}
f="$data/dynamic-security.json"

if [ ! -s "$f" ]; then
	: "${MQTT_ADMIN_USERNAME:?required on the first start}" "${MQTT_ADMIN_PASSWORD:?required on the first start}"
	if [ "${#MQTT_ADMIN_PASSWORD}" -lt 24 ]; then
		echo "coldtrace-broker: MQTT_ADMIN_PASSWORD must be at least 24 characters" >&2
		exit 1
	fi
	umask 077
	mosquitto_ctrl dynsec init "$f" "$MQTT_ADMIN_USERNAME" "$MQTT_ADMIN_PASSWORD" >/dev/null
	echo "coldtrace-broker: created $f"
fi
if [ -n "$owner" ]; then
	chown "$owner" "$data" "$f"
fi
chmod 600 "$f"

# The broker never needs the admin password itself.
exec env -u MQTT_ADMIN_PASSWORD mosquitto -c "$conf"
