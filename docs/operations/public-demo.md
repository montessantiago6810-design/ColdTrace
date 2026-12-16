# Public demo: deployment, nightly reset and monitoring

The public demo is the [staging stack](staging.md) with `public_demo = true`.
Everything in it is fictional: the seeded organizations (Nordic Pharma,
Fresh Fleet), their accounts and the simulated sensors. Nothing real may be
entered — anyone with the published password can read it, and it is deleted
every night.

## What changes with `public_demo = true`

| Part | Private staging | Public demo |
|---|---|---|
| Demo accounts' password | generated (`random_password.demo`) | `var.demo_password`, published on purpose (≥12 characters, no template value) |
| Simulator | optional 24-hour soak (`soak_enabled`) | worker `<name>-demo-simulator`: `coldtrace-soak` with `SOAK_REPEAT=true`, registers `demo_simulator_devices` sensors (default 4) as `devi@nordic-pharma.example` under `DEMO<UTC time>` and publishes one reading per minute for `demo_simulator_cycle_ticks` minutes (default 60), then registers a fresh fleet, forever |
| Data | kept | cron job `<name>-demo-reset` runs `coldtrace-demo-reset` on `demo_reset_schedule` (default `0 4 * * *` UTC) |
| AI features | mock model | mock model (`COLDTRACE_AI_PROVIDER=mock` on the API; no model credentials exist) |
| Render notifications | failures only | failures only, incl. the simulator and every reset |

`public_demo` requires `seed_demo = true` (Terraform refuses otherwise).
The dashboard is the only public part, as in staging: the API, the broker and
the database stay on Render's private network, so the simulator publishes
from inside it.

## Deploying

```sh
cd infra/staging
export TF_VAR_demo_password='…'   # the password you will publish
terraform apply -var-file=demo.tfvars   # public_demo = true, domain = demo.…
```

Then publish the sign-in details next to the link, e.g. "dispatcher
`dana@nordic-pharma.example`, quality reviewer `quinn@nordic-pharma.example`,
password `…` — fictional data, reset nightly at 04:00 UTC". Every seeded
account works; see [role matrix](../security/role-matrix.md) for what each
can do.

## The nightly reset

`coldtrace-demo-reset` (`deploy/staging/demo-reset.sh`, in the `go` image):

1. refuses (exit 2) unless `COLDTRACE_ENV=staging` and
   `COLDTRACE_PUBLIC_DEMO=true` — only the cron job sets the latter;
2. `coldtrace-migrate down-to 0` drops every ColdTrace table and view;
3. `coldtrace-migrate up` recreates them;
4. `coldtrace-seed -allow-staging` creates the demo organizations and
   accounts again with `COLDTRACE_DEMO_PASSWORD`.

What visitors notice: they are signed out (sessions are gone) and the board,
shipments, alerts and cases are empty again. Readings from the fleet that
was publishing are dropped by the ingestor (its devices no longer exist;
the pipeline page counts them as dropped), and the simulator's next cycle —
at most `demo_simulator_cycle_ticks` minutes later — registers a fresh fleet.
The API, ingestor, evaluator and alerter keep running across the reset; a
request that lands during the few seconds the tables are missing fails and
the next one works.

Not reset: the broker's dynamic security file keeps the old sensors'
credentials (about `24 × 60 / demo_simulator_cycle_ticks ×
demo_simulator_devices` = 96 a day with the defaults). They can only
publish into topics no device row matches. To clear them, redeploy the
broker with a fresh disk (runbook in [staging](staging.md#credential-rotation)).

Run a reset by hand from the Render dashboard ("Trigger run" on the cron
job). A failed reset leaves the previous data in place and e-mails the
owner.

## Monitoring

Two independent alarms:

1. **Render** e-mails on failed deploys, crashed services (including the
   simulator) and failed cron runs: every service sets
   `notification_override = failure`.
2. **Outside-in smoke test** every 30 minutes:
   `.github/workflows/demo-monitor.yml` runs `go run ./tools/demosmoke` against
   the public URL. A failing check fails the workflow, and GitHub e-mails
   about failed scheduled runs; the JSON report is kept for 14 days.
   Configure repository variable `DEMO_WEB_URL` (enables the job),
   optionally `DEMO_EXPECT_VERSION`, and the secret `DEMO_SMOKE_PASSWORD`.

The smoke test only reads, besides signing in and out:

| Check | Passes when |
|---|---|
| `healthz` | `GET /healthz` answers `ok` |
| `security_headers` | the sign-in page has a CSP, `nosniff` and `X-Frame-Options: DENY` |
| `api_health` | the overview shows the API online, with `DEMO_EXPECT_VERSION` if set |
| `sign_in` | the demo dispatcher signs in (303 + session cookie) |
| `board` | the live board renders |
| `live_stream` | `/board/stream` answers `text/event-stream` and sends data within the timeout |
| `ingestion` | the pipeline page's `ingest_lag` is ok/warning, or — since the simulator's sensors are on no shipment — `dropped_readings` is ok/warning (readings received in the last 24 hours); never critical |
| `sign_out` | sign-out answers 303 to `/login` (the API session is revoked) |

Exit status 0 means every check passed, 1 a check failed, 2 bad
configuration (e.g. a plain `http://` URL without `-allow-http`). The
password is never printed. Run it by hand:

```sh
DEMO_WEB_URL=https://demo.coldtrace.example DEMO_SMOKE_PASSWORD=… go run ./tools/demosmoke
```

(`terraform output demo_smoke_command` prints the line for the deployed
domain.) Right after the nightly reset `ingestion` may fail until the
simulator's next cycle starts; a single failure in the half hour after the
reset is expected, two in a row are not.

With `otlp_endpoint` set, the Go services also export metrics and traces
([pipeline health](pipeline-health.md)).

## Verification

Without a Render account:

- `terraform test`: 14 runs on mocked providers, including the public demo
  wiring (published password instead of a generated one, the simulator's
  settings and private addresses, the reset job's image, schedule and
  environment, no broker credentials in either, failure notifications
  everywhere), the `seed_demo` precondition and template-password refusal.
- `internal/demosmoke` tests against a fake dashboard: a healthy demo, each
  problem failing its own check, unassigned sensors counting as live,
  configuration refused before any request.
- A staging-like local stack (`COLDTRACE_ENV=staging`, embedded PostgreSQL
  17, Mosquitto, the built dashboard, binaries from this commit): the
  smoke test passed 8/8 against the real pages with the looping simulator
  (3 sensors, 4 ticks of 10 s per cycle); `coldtrace-demo-reset` refused
  without the flag and outside staging, then emptied devices and readings
  and re-seeded the accounts while the API, ingestor and evaluator kept
  running with no warnings; the smoke test passed 8/8 again once the next
  fleet registered.
- Not run here: an actual apply, Render's cron scheduler, the workflow on
  GitHub.
