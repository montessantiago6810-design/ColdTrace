#!/bin/sh
# Nightly reset of the public demo (Render cron job). Visitors sign in with a
# published password and may change anything their role allows, so every
# night the schema is rolled all the way back and rebuilt:
#
#   1. coldtrace-migrate down-to 0   drops every ColdTrace table and view;
#   2. coldtrace-migrate up          recreates them;
#   3. coldtrace-seed -allow-staging the fictional organizations and accounts.
#
# Refused unless COLDTRACE_ENV=staging and COLDTRACE_PUBLIC_DEMO=true: it
# deletes every reading, shipment, alert and case. Devices registered on the
# broker stay there; their readings are dropped by the ingestor (the devices
# are gone) and the demo simulator registers a fresh fleet within one cycle.
# Signed-in visitors are signed out (their sessions are gone too).
set -eu

if [ "${COLDTRACE_ENV:-}" != staging ] || [ "${COLDTRACE_PUBLIC_DEMO:-}" != true ]; then
	echo "coldtrace-demo-reset: refused: needs COLDTRACE_ENV=staging and COLDTRACE_PUBLIC_DEMO=true" >&2
	exit 2
fi
: "${COLDTRACE_DEMO_PASSWORD:?}"

started=$(date -u +%s)
coldtrace-migrate down-to 0
coldtrace-migrate up
coldtrace-seed -allow-staging >/dev/null
echo "coldtrace-demo-reset: demo data reset in $(($(date -u +%s) - started)) s"
