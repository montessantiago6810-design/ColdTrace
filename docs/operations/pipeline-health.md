# Pipeline health

Two views of the same pipeline (device → MQTT → ingestor → readings →
evaluator → alerts → outbox → notification jobs):

- **The pipeline page** (`/pipeline`, `GET /api/v1/orgs/{org}/pipeline`) is
  per organization and read from the database at request time, so it works
  without any monitoring stack. Dispatchers, site managers and device
  admins can read it; site managers can retry dead notifications.
- **OpenTelemetry** metrics and traces (`COLDTRACE_OTEL=otlp`) describe the
  shared pipeline for whoever operates it. They carry no organization,
  device or user identifiers.

## Checks

`internal/pipeline.Policy.Assess` turns the figures into six checks. The
page's overall status is the worst of them; `idle` means there was nothing
to judge (no shipment in transit, no traffic).

| Check | Figure | OK | Warning | Critical |
|---|---|---|---|---|
| `ingest_lag` — live data delay | 95th percentile of received − measured for MQTT readings of the watched sensors measured in the last 15 min | ≤ 2 min | > 2 min | > 10 min |
| `dropped_readings` | `ingest_counters` of the last 24 h | none dropped | any reading from an unknown or revoked device | — |
| `evaluator` — rule evaluation | least recent evaluator visit among live assignments (active, shipment in transit or delivered, not finalized) | ≤ 1 min ago | > 1 min, or a live assignment never visited | > 5 min |
| `notification_delivery` | oldest outbox event not yet queued, or oldest due job | nothing waiting, or ≤ 2 min | > 2 min | > 10 min |
| `dead_jobs` — failed notifications | jobs in the dead-letter set | none | any | — |
| `stale_sensors` — quiet sensors | watched sensors (active, assigned now to a shipment in transit) whose newest reading was measured more than 15 min ago, or never | none | any | — |

A retry whose backoff has not ended is not "waiting": its due time is in
the future, so a notification being retried patiently does not raise the
delivery check until it is overdue.

Thresholds are `pipeline.DefaultPolicy`; the stale threshold equals the
dispatcher board's (`board.DefaultPolicy`), so a quiet sensor shows as
stale in both places at the same moment.

The page also shows the figures behind the checks: readings per UTC hour
(received / stored / duplicates / dropped), the largest watermark delay
(the watermark trails the newest reading by the allowed lateness on
purpose, so a few minutes is normal), queued/retrying/running/dead job
counts and the newest 20 dead jobs with their last error, and up to 50
quiet sensors with their shipment.

Every figure is read in one repeatable-read, read-only transaction
(`store.PipelineStore.Health`) and scoped to the organization in SQL;
another organization's dead job is a 404 for retry.

## Ingest counters

`ingest_counters` (migration 00010) keeps, per organization and UTC hour of
receipt, what the batch writer did with the readings it received:
`received = inserted + duplicates + dropped` (a CHECK). The counters are
updated in the same transaction as the readings (`store.ReadingStore`), in
key order so concurrent writers never deadlock on them, and they count
backfilled batches too. Messages refused before the writer (payloads that
do not decode, topics that do not parse) have no trusted organization and
are counted only in the `coldtrace.ingest.readings{outcome="rejected"}`
metric.

## OpenTelemetry

`internal/platform/telemetry.Setup` installs the providers. With
`COLDTRACE_OTEL=none` (default) the instruments are no-ops.

| Instrument | Kind | Attributes | Meaning |
|---|---|---|---|
| `coldtrace.ingest.readings` | counter | `outcome` = inserted, duplicate, dropped, rejected | Readings by fate |
| `coldtrace.ingest.lag` | histogram (s) | — | Measure → commit time of each reading of a batch that was all new |
| `coldtrace.ingest.batch.duration` | histogram (s) | — | Time to store one batch, retries included |
| `coldtrace.evaluator.steps` | counter | `outcome` = ok, error | Assignment steps |
| `coldtrace.evaluator.lag` | histogram (s) | — | Clock − watermark after each step of a live assignment |
| `coldtrace.jobs.attempts` | counter | `kind`, `outcome` = succeeded, retry, dead | Job attempts |
| `coldtrace.jobs.duration` | histogram (s) | `kind`, `outcome` | Time per job attempt |

The two lag histograms use buckets from 0.5 s to a day (backfilled
readings can be days old). Spans: `ingest batch`, `evaluator step`,
`job <kind>`; failed steps and jobs record the error and set an error
status. Traces are sampled at 10 % (parent-based).

Ingest lag in the metric is measure → commit; on the page it is
measure → receive (from the stored rows). Both include the device's clock
error; a device whose clock runs ahead shows 0 (negative lags are clamped).

## Runbook

| Symptom | Look at | Likely cause |
|---|---|---|
| `notification_delivery` critical, outbox events waiting | alerter logs | `cmd/alerter` not running or cannot reach the database |
| Jobs retrying, `last_error` from the adapter | dead/retrying rows, adapter logs | Mail sandbox directory not writable; once fixed, retry the dead ones |
| Dead jobs with `alerts: not found` | — | Event for an alert that does not exist (data repaired by hand); retrying will not help |
| `evaluator` critical | evaluator logs, `coldtrace.evaluator.steps{outcome="error"}` | `cmd/evaluator` stopped or failing on one assignment |
| `ingest_lag` warning, readings still arriving | `coldtrace.ingest.batch.duration`, broker queue | Database slow or the ingestor saturated (backpressure reaches the broker) |
| Dropped readings | device registry | A revoked or unregistered device is still publishing (its broker account should be gone — check the revocation) |
| Quiet sensors | shipment page, the device | Battery, no coverage, or the sensor was never switched on |

## Tests

- `internal/pipeline`: every threshold and its boundary, idle states,
  totals, durations in words.
- `internal/api/pipeline_test.go`: roles, organization scoping, CSRF,
  malformed and foreign job IDs, not dead / no attempts left.
- `internal/store/jobs_integration_test.go` (PostgreSQL): ingest counters
  per organization and hour, the sum CHECK, live lag and last receipt,
  stale sensor and evaluator ageing, scoping.
- `internal/ingest/telemetry_test.go`, `internal/evaluator` and
  `internal/jobs` tests read the instruments through a manual reader.
