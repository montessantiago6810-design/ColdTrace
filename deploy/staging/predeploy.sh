#!/bin/sh
# Runs before every API release (Render pre-deploy command). A failure stops
# the release before any new code serves traffic.
#
#   1. apply pending migrations (they are embedded in coldtrace-migrate);
#   2. with COLDTRACE_STAGING_SEED_DEMO=true, create or update the fictional
#      demo organizations and accounts (idempotent; staging only).
set -eu

seed=${COLDTRACE_STAGING_SEED_DEMO:-false}
case "$seed" in
true)
	if [ "${COLDTRACE_ENV:-}" != staging ]; then
		echo "coldtrace-predeploy: demo seeding is for COLDTRACE_ENV=staging only" >&2
		exit 1
	fi
	;;
false) ;;
*)
	echo "coldtrace-predeploy: COLDTRACE_STAGING_SEED_DEMO must be true or false" >&2
	exit 1
	;;
esac

coldtrace-migrate up

if [ "$seed" = true ]; then
	coldtrace-seed -allow-staging >/dev/null
	echo "coldtrace-predeploy: demo accounts up to date"
fi
