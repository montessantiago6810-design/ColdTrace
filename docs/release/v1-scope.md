# ColdTrace v1 scope

Version: `1.0.0-rc.1` (release candidate, frozen 2026-12-16)

This document freezes what v1 contains. From the release candidate on, the
lists below change only on purpose: tests compare them with the code, so a
route, binary, migration or versioned format added or removed after the
freeze fails CI until this document says so.

| Checked by | What |
|---|---|
| `internal/api/release_scope_test.go` | the HTTP routes |
| `internal/release/files_test.go` | version numbers, binaries, latest migration, versioned formats, changelog heading |

## In v1

- **Identity:** e-mail/password sign-in, cookie sessions with CSRF header,
  five roles per organization (dispatcher, quality reviewer, site manager,
  auditor, device admin), every organization route scoped and audited
  ([role matrix](../security/role-matrix.md)).
- **Devices and ingestion:** per-device broker credentials (Mosquitto dynamic
  security), MQTT readings acknowledged only after commit, signed gateway
  backfill, each reading stored once ([ingestion](../ingestion.md)).
- **Shipments:** versioned product profiles, shipment lifecycle,
  non-overlapping device assignments, readings rolled up per minute and
  quarter hour ([shipments](../shipments.md)).
- **Rules and alerts:** pure rule engine (thresholds, excursion duration,
  cumulative time, gaps, MKT), watermarked evaluator, alert acknowledgment,
  escalation and notification outbox ([rule catalog](../rules/catalog.md),
  [evaluator](../evaluator.md), [alerts](../alerts.md)).
- **Dashboard:** live board over SSE, shipments, cases with hashed evidence
  snapshots, QA disposition with step-up, CSV shipment report, pipeline
  health ([dispositions and reports](../cases/dispositions-and-reports.md),
  [pipeline health](../operations/pipeline-health.md)).
- **AI assistance (mock provider by default):** validated incident summary
  drafts that cite case facts, and shipment filter suggestions that only
  fill typed filters ([incident summaries](../ai/incident-summaries.md),
  [shipment filters](../ai/shipment-filters.md)).
- **Operations:** staging on Render ([staging](../operations/staging.md)),
  public demo with nightly reset and monitoring ([public demo](../operations/public-demo.md)),
  per-user rate limits, security headers and CSP, dependency scanning.

## Frozen surfaces

### HTTP routes

<!-- routes:start -->
- `GET /api/v1/auth/session`
- `GET /api/v1/health`
- `GET /api/v1/orgs/{org}/alerts`
- `GET /api/v1/orgs/{org}/alerts/{id}`
- `GET /api/v1/orgs/{org}/board`
- `GET /api/v1/orgs/{org}/cases`
- `GET /api/v1/orgs/{org}/cases/{id}`
- `GET /api/v1/orgs/{org}/cases/{id}/ai-drafts`
- `GET /api/v1/orgs/{org}/cases/{id}/disposition`
- `GET /api/v1/orgs/{org}/cases/{id}/facts`
- `GET /api/v1/orgs/{org}/cases/{id}/report.csv`
- `GET /api/v1/orgs/{org}/cases/{id}/snapshot`
- `GET /api/v1/orgs/{org}/devices`
- `GET /api/v1/orgs/{org}/devices/{id}`
- `GET /api/v1/orgs/{org}/members`
- `GET /api/v1/orgs/{org}/pipeline`
- `GET /api/v1/orgs/{org}/profiles`
- `GET /api/v1/orgs/{org}/profiles/{id}`
- `GET /api/v1/orgs/{org}/shipments`
- `GET /api/v1/orgs/{org}/shipments/{id}`
- `GET /api/v1/orgs/{org}/shipments/{id}/readings`
- `GET /api/v1/orgs/{org}/stream`
- `POST /api/v1/auth/login`
- `POST /api/v1/auth/logout`
- `POST /api/v1/ingest/backfill`
- `POST /api/v1/orgs/{org}/alerts/{id}/acknowledge`
- `POST /api/v1/orgs/{org}/alerts/{id}/resolve`
- `POST /api/v1/orgs/{org}/cases`
- `POST /api/v1/orgs/{org}/cases/{id}/ai-drafts`
- `POST /api/v1/orgs/{org}/cases/{id}/ai-drafts/{draft}/accept`
- `POST /api/v1/orgs/{org}/cases/{id}/ai-drafts/{draft}/dismiss`
- `POST /api/v1/orgs/{org}/cases/{id}/disposition`
- `POST /api/v1/orgs/{org}/devices`
- `POST /api/v1/orgs/{org}/devices/{id}/revoke`
- `POST /api/v1/orgs/{org}/pipeline/jobs/{id}/retry`
- `POST /api/v1/orgs/{org}/profiles`
- `POST /api/v1/orgs/{org}/profiles/{id}/versions`
- `POST /api/v1/orgs/{org}/shipments`
- `POST /api/v1/orgs/{org}/shipments/filter-suggestions`
- `POST /api/v1/orgs/{org}/shipments/{id}/assignments`
- `POST /api/v1/orgs/{org}/shipments/{id}/assignments/{assignment}/end`
- `POST /api/v1/orgs/{org}/shipments/{id}/cancel`
- `POST /api/v1/orgs/{org}/shipments/{id}/close`
- `POST /api/v1/orgs/{org}/shipments/{id}/deliver`
- `POST /api/v1/orgs/{org}/shipments/{id}/start`
<!-- routes:end -->

### MQTT topics

Devices publish to `coldtrace/v1/orgs/<org>/devices/<device>/readings` and
`…/status`; nothing else is allowed by the broker
([device identity](../security/device-identity.md)).

### Binaries

<!-- binaries:start -->
- `coldtrace-alerter` (`cmd/alerter`)
- `coldtrace-api` (`cmd/api`)
- `coldtrace-evaluator` (`cmd/evaluator`)
- `coldtrace-ingestor` (`cmd/ingestor`)
- `coldtrace-migrate` (`cmd/migrate`)
- `coldtrace-seed` (`cmd/seed`)
- `coldtrace-simulator` (`cmd/simulator`)
<!-- binaries:end -->

### Database

Latest migration in v1:

<!-- migration:start -->
- `00012_case_dispositions.sql`
<!-- migration:end -->

Later releases only add migrations after this one.

### Versioned formats

Stored records and model prompts carry these versions; changing what one
means needs a new version, not an edit.

<!-- formats:start -->
- rule engine `rules-1.0.0`
- case facts envelope `coldtrace-case-facts/1`
- incident summary prompt `incident-summary.v1`
- shipment filter prompt `shipment-filter.v1`
- disposition record `coldtrace-disposition/1`
<!-- formats:end -->

## Not in v1 (v1.1 backlog)

- Alert latency measured under load, and end-to-end MQTT throughput against
  the charter's 5,000 readings/s (only write-only throughput is measured).
- 24-hour staging soak and a hosted public demo; real Terraform apply.
- Chaos beyond the ingestor: broker restart, database failover, evaluator
  kills.
- Restore rehearsal with replay equivalence; data retention policy, privacy
  notice and incident playbook.
- Evaluation of the AI drafts against a labelled set; CAPA drafts and a PDF
  case report.
- Onboarding tour and empty-state polish in the dashboard.
- Running the continuous-aggregate (TimescaleDB) branch in CI-like local
  checks; it is exercised only where TimescaleDB is available.

## Releasing

1. Set the version in `VERSION` and `web/package.json`; update the version
   line at the top of this document.
2. After the release branch is merged into `main`, run `make changelog` on
   `main`, commit `CHANGELOG.md`, and tag the merge: `git tag -a v<version>`.
3. Images built from the tag report the version: the Go binaries read it
   from `VERSION` at build time (`GET /api/v1/health` returns it).
