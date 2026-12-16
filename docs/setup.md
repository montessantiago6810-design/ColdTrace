# Local setup

This guide covers what exists today: the Go API and migration tool, the
SvelteKit dashboard, the Compose stack (TimescaleDB and Mosquitto), the
MQTT ingestor, the fleet simulator, the rule evaluator and the alerter. The
job worker is added in a later milestone.

## Prerequisites

| Tool | Version | Used for |
|---|---|---|
| Go | 1.26 (see `go.mod`) | API, migrations, tests |
| Node.js | 22.17 or newer | SvelteKit dashboard |
| Docker with Compose v2 | recent | TimescaleDB, Mosquitto, integration tests |
| GNU Make | 4.x | the commands below |
| golangci-lint | v2.15 | `make lint` (optional locally, enforced in CI) |
| sqlc | v1.29 | `make sqlc` / `make sqlc-check` (only when changing queries) |
| A C compiler | any | `make test-race` (the race detector needs cgo) |

## Quick start

```sh
cp .env.example .env      # then set the passwords (POSTGRES_PASSWORD, MQTT_ADMIN_PASSWORD, COLDTRACE_DEMO_PASSWORD)
make dev
```

`make dev` runs four steps:

1. `make infra`: `docker compose up -d --wait` starts TimescaleDB and
   Mosquitto and waits for their health checks. On the first start the
   one-shot `mosquitto-init` service creates the broker's dynamic security
   file with the admin from `MQTT_ADMIN_USERNAME` / `MQTT_ADMIN_PASSWORD`.
2. `make migrate`: applies the goose migrations embedded in
   `internal/store/migrations`.
3. `make seed`: creates the fictional demo organizations and accounts
   (below), all with the password in `COLDTRACE_DEMO_PASSWORD`. Running it
   again resets their passwords and roles.
4. `make run`: starts the Go API on <http://127.0.0.1:8080> and the
   dashboard on <http://127.0.0.1:5173>. Ctrl-C stops both; when either one
   exits, the other is stopped too.

Check that the API is up:

```sh
curl http://127.0.0.1:8080/api/v1/health
```

`make infra-down` stops the containers and keeps the data volumes;
`docker compose down -v` also deletes them.

All published ports are bound to `127.0.0.1`. The broker refuses anonymous
clients: every device gets its own username, password and publish-only ACL
when it is registered (see [device identity](security/device-identity.md)).
Changing `MQTT_ADMIN_PASSWORD` after the first start has no effect on an
existing volume; `docker compose down -v` starts over.

### Readings from the simulator

With `make dev` running, in two more terminals:

```sh
make ingest                       # subscribes to every device's readings topic
make sim-register SIM_DEVICES=20  # once: registers SIM-0001… as devi@nordic-pharma.example
make simulate                     # 120 readings per device, with duplicates, reordering, gaps and a skewed clock
```

`make sim-register` signs in with `COLDTRACE_DEMO_PASSWORD` (or
`COLDTRACE_SIM_PASSWORD`) and writes each device's one-time broker
credentials to `.sim/fleet.json` (mode 0600, git-ignored). `make simulate`
connects once per device with those credentials, so the simulator goes
through the same ACLs as real sensors. Useful flags (`SIM_ARGS`, see
`go run ./cmd/simulator run -h`):

| Flag | Meaning |
|---|---|
| `-ticks`, `-interval`, `-start` | Readings per device, measuring interval (1m), start time (default: so the run ends now) |
| `-tick-delay` | Real time between ticks; 0 publishes as fast as the broker acknowledges |
| `-seed` | Same seed and flags → the same stream, byte for byte |
| `-duplicates` | Probability a reading is published twice |
| `-reorder`, `-reorder-max-delay` | Probability a reading is held back up to N ticks |
| `-gaps`, `-gap-ticks` | Probability a device goes silent for N ticks (its seq numbers are skipped) |
| `-skewed-devices`, `-skew` | The first N devices report a clock running ahead |
| `-door-open` | Probability per tick that a door opens and the temperature climbs |
| `-print` | Write the messages as JSON lines instead of publishing |

The ingestor creates its own subscribe-only broker account
(`coldtrace-ingestor`, password `COLDTRACE_INGEST_MQTT_PASSWORD`) through
the admin connection at start, then:

- subscribes to `coldtrace/v1/orgs/+/devices/+/readings` with QoS 1 and a
  persistent session, with automatic acknowledgements turned off;
- validates each payload (`internal/ingest/reading.go`); malformed ones are
  counted, logged by code and device ID (never by content) and dropped;
- collects up to `COLDTRACE_INGEST_BATCH_SIZE` readings or waits
  `COLDTRACE_INGEST_FLUSH_INTERVAL`, `COPY`s them into a transaction-local
  staging table and inserts them with `ON CONFLICT DO NOTHING`, keeping only
  readings of active devices of the organization named in the topic;
- acknowledges the messages only after that transaction commits. If the
  database is down the batch is retried; if the ingestor stops, the broker
  keeps the unacknowledged messages for its next start.

Redelivered and duplicate readings are dropped by the unique key
`(device_id, seq, measured_at)`. Every 30 seconds the ingestor logs its
counters (received, inserted, duplicates, unknown device, rejected).
Gateways that were offline send their buffered readings to the API instead:
signed batches to `POST /api/v1/ingest/backfill`, stored with the same
validation and the same idempotent write. The payload schema, the signature
scheme, the guarantees and throughput numbers are in
[ingestion.md](ingestion.md).

`deploy/mosquitto/mosquitto.conf` raises `max_inflight_messages` to 1000:
the broker must allow a full batch of unacknowledged deliveries, otherwise
batches never fill and its queue overflows under load.

### Demo accounts

| Email | Organization | Roles |
|---|---|---|
| `dana@nordic-pharma.example` | nordic-pharma | dispatcher |
| `quinn@nordic-pharma.example` | nordic-pharma | quality_reviewer |
| `sam@nordic-pharma.example` | nordic-pharma | site_manager |
| `ari@nordic-pharma.example` | nordic-pharma | auditor |
| `devi@nordic-pharma.example` | nordic-pharma | device_admin |
| `felix@fresh-fleet.example` | fresh-fleet | device_admin, dispatcher |

`cmd/seed` refuses to run unless `COLDTRACE_ENV` is `local` or `test`, or
`staging` with `-allow-staging` (the staging demo, see
[docs/operations/staging.md](operations/staging.md)). It never seeds production.

Sign in on the dashboard at <http://127.0.0.1:5173/login> with one of these
accounts. Device admins land on **Devices**, where they can register a device
(its MQTT credentials are shown once) and revoke it; other roles see the list
read-only. The dashboard keeps the API session in its own HttpOnly cookies
and calls the API from the server, so the browser never holds the API tokens.

Or sign in and register a device with curl:

```sh
curl -c /tmp/ct.jar -H 'Content-Type: application/json' \
  -d '{"email":"devi@nordic-pharma.example","password":"<COLDTRACE_DEMO_PASSWORD>"}' \
  http://127.0.0.1:8080/api/v1/auth/login            # note csrfToken in the response
curl -b /tmp/ct.jar -H 'X-CSRF-Token: <csrfToken>' -H 'Content-Type: application/json' \
  -d '{"serial":"LOG-0001","kind":"sensor","displayName":"Reefer 7 probe","calibrationDueOn":"2027-06-30"}' \
  http://127.0.0.1:8080/api/v1/orgs/nordic-pharma/devices
```

The response contains the device's MQTT username, client ID, password and
topics. The password is shown only once.

## Make targets

Run `make help` for the full list.

| Target | What it does |
|---|---|
| `make dev` | `infra` + `migrate` + `seed` + `run` |
| `make infra` / `make infra-down` | Start / stop the Compose stack |
| `make migrate` / `make migrate-status` | Apply migrations / show which are applied |
| `make seed` | Create or reset the demo organizations and accounts |
| `make api` / `make web` | Run only the API / only the dashboard |
| `make ingest` | Run the MQTT ingestor |
| `make evaluate` | Run the rule evaluator ([evaluator.md](evaluator.md)); `go run ./cmd/evaluator -once` makes one pass |
| `make alert` | Run the alerter ([alerts.md](alerts.md)): escalation timers and notifications; `go run ./cmd/alerter -once` makes one pass |
| `make sim-register` / `make simulate` | Register simulated sensors / publish simulated readings (`SIM_DEVICES`, `SIM_ARGS`) |
| `make demo` | `migrate` + `seed`, then runs the API, ingestor, evaluator and alerter, registers a fresh simulated fleet and publishes readings with faults (`DEMO_DEVICES`, `DEMO_SEED`, `DEMO_ARGS`; binaries, logs and fleet credentials in `.demo/`); Ctrl-C stops everything |
| `make changelog` | Rewrite `CHANGELOG.md` from the merges on `main` ([v1 scope](release/v1-scope.md#releasing)) |
| `make check` | `vet`, `lint`, `test`, `sqlc-check`, `web-check`, `web-test` |
| `make test-race` | Go unit tests with the race detector |
| `make test-integration` | Store tests against TimescaleDB, broker ACL tests against Mosquitto (see below) |
| `make sqlc` | Regenerate `internal/store/db` after editing `internal/store/queries` |
| `make fmt` | gofmt + goimports |
| `make web-build` | Production build of the dashboard |

Every recipe loads `.env` first, so the Go binaries and the dashboard use the
same values as Compose.

## Environment variables

Copy `.env.example` to `.env`; `.env` is git-ignored. Empty values count as
unset.

### Compose

| Variable | Default | Notes |
|---|---|---|
| `POSTGRES_USER` | `coldtrace` | Database superuser created by the container |
| `POSTGRES_PASSWORD` | none, required | Compose refuses to start without it |
| `POSTGRES_DB` | `coldtrace` | |
| `POSTGRES_PORT` | `5432` | Host port, bound to 127.0.0.1 |
| `MQTT_PORT` | `1883` | Host port, bound to 127.0.0.1 |
| `MQTT_ADMIN_USERNAME` | `coldtrace-admin` | Dynamic security admin created on the broker's first start |
| `MQTT_ADMIN_PASSWORD` | none, required | Compose refuses to start without it |

### Go binaries (`internal/platform/config`)

| Variable | Default | Notes |
|---|---|---|
| `COLDTRACE_ENV` | `local` | `local`, `test`, `staging` or `production` |
| `COLDTRACE_HTTP_ADDR` | `127.0.0.1:8080` | `host:port` the API listens on |
| `COLDTRACE_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `COLDTRACE_LOG_FORMAT` | `json` | `json` or `text` |
| `COLDTRACE_SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown limit, between 0s and 5m |
| `COLDTRACE_DATABASE_URL` | none | `postgres://` URL. Required by `cmd/migrate` and `cmd/seed`; without it the API serves only the health check. In `staging` and `production` a non-loopback host needs `sslmode=require`, `verify-ca` or `verify-full` |
| `COLDTRACE_SESSION_MAX_AGE` | `12h` | Absolute session lifetime, 15m–168h |
| `COLDTRACE_SESSION_IDLE_TIMEOUT` | `2h` | Session ends after this long without a request; at least 5m and not above the max age |
| `COLDTRACE_COOKIE_SECURE` | `false` for `local`/`test`, else `true` | Secure, `__Host-` prefixed session cookie. Cannot be `false` in staging or production |
| `COLDTRACE_MQTT_URL` | none | Broker for device provisioning (`tcp://`, `ssl://` or `mqtts://`; production needs TLS). Without it, or if the broker is unreachable at start-up, device registration and revocation answer 503 |
| `COLDTRACE_MQTT_ADMIN_USERNAME` / `COLDTRACE_MQTT_ADMIN_PASSWORD` | none | Dynamic security admin; required with `COLDTRACE_MQTT_URL` |
| `COLDTRACE_DEMO_PASSWORD` | none | `cmd/seed` only: password for every demo account, 12+ characters |
| `COLDTRACE_INGEST_MQTT_PASSWORD` | none | `cmd/ingestor` only (required, 16+ characters): password of the ingestor's broker account, set at every start |
| `COLDTRACE_INGEST_BATCH_SIZE` | `500` | Most readings per transaction, 1–5000. Keep it at or below the broker's `max_inflight_messages` |
| `COLDTRACE_INGEST_FLUSH_INTERVAL` | `250ms` | Longest wait before a partial batch is written, 10ms–10s |
| `COLDTRACE_EVAL_INTERVAL` | `5s` | `cmd/evaluator`: pause between passes, 100ms–10m |
| `COLDTRACE_EVAL_ALLOWED_LATENESS` | `5m` | How far the watermark trails the newest reading, 0–24h |
| `COLDTRACE_EVAL_IDLE_TIMEOUT` | `15m` | A sensor silent this long no longer holds the watermark back (≥ allowed lateness, ≤ 7 days) |
| `COLDTRACE_EVAL_EXPECTED_INTERVAL` | `1m` | Sensor reporting interval, whole minutes; gap threshold = 3 × this |
| `COLDTRACE_EVAL_BATCH` | `200` | Most assignments per pass, 1–10000 |
| `COLDTRACE_ALERT_INTERVAL` | `5s` | `cmd/alerter`: pause between passes, 100ms–10m |
| `COLDTRACE_ALERT_BATCH` | `100` | Most alerts escalated, outbox events queued and notification jobs run per pass, 1–1000 |
| `COLDTRACE_ALERT_ESCALATE_AFTER` | `15m,1h` | Time since an alert opened at which it reaches escalation levels 1 and 2 if nobody acknowledged it; at most 2 steps, whole minutes, increasing, 1m–7 days; `off` disables escalation |
| `COLDTRACE_NOTIFY` | `log` | Notification adapter: `log` (one log line, no addresses) or `mailbox` (email sandbox) |
| `COLDTRACE_NOTIFY_MAILBOX_DIR` | none | With `mailbox`: directory (created 0700) that receives one `<event id>.eml` file per notification |
| `COLDTRACE_NOTIFY_MAX_ATTEMPTS` | `8` | Delivery attempts of one notification job before it is dead-lettered, 1–20 (backoff 30 s doubling up to 30 min) |
| `COLDTRACE_AI_PROVIDER` | `mock` | API: incident summary drafts and natural-language shipment filters from `mock`, `hosted` or `local` (OpenAI-compatible) models, or `off`. See `docs/ai/incident-summaries.md` and `docs/ai/shipment-filters.md` |
| `COLDTRACE_AI_BASE_URL` / `COLDTRACE_AI_MODEL` / `COLDTRACE_AI_API_KEY` | — | API: endpoint, model and key for `hosted`/`local` (key required for hosted, https only) |
| `COLDTRACE_AI_TIMEOUT` | `30s` | API: one model call, 1s–2m |
| `COLDTRACE_AI_DAILY_DRAFTS` | `50` | API: drafts per organization per UTC day (0 = no limit) |
| `COLDTRACE_RATE_LIMIT_PER_USER` | `600` | API: requests per signed-in user per minute, 0–100000 (0 = no limit); over it → 429 `rate_limited` with `Retry-After` |
| `COLDTRACE_RATE_LIMIT_WRITES_PER_USER` | `120` | API: state-changing requests (POST/PUT/PATCH/DELETE) per signed-in user per minute, 0–100000 (0 = no limit) |
| `COLDTRACE_OTEL` | `none` | Every binary: `otlp` exports OpenTelemetry metrics (every 15 s) and traces (10 % sampled) over OTLP/HTTP to the collector in the standard `OTEL_EXPORTER_OTLP_ENDPOINT` / `OTEL_EXPORTER_OTLP_HEADERS` variables. See `docs/operations/pipeline-health.md` |

Invalid values stop the binary at start-up with one line per problem. The
database URL and passwords are never written to logs or error messages.

### Dashboard (`web/src/env.ts`)

| Variable | Default | Notes |
|---|---|---|
| `COLDTRACE_API_URL` | `http://127.0.0.1:8080` | Base URL of the Go API, read on the server only |
| `ORIGIN` | — | Production server only (`node build`): the public URL, e.g. `https://coldtrace.example`. SvelteKit uses it to refuse cross-site form posts |

### Tests

| Variable | Notes |
|---|---|
| `COLDTRACE_TEST_DATABASE_URL` | When set, `make test-integration` uses this empty, disposable database instead of starting a TimescaleDB container. The tests roll its schema back to version 0 and migrate it up again. |
| `COLDTRACE_TEST_MQTT_URL`, `COLDTRACE_TEST_MQTT_ADMIN_USERNAME`, `COLDTRACE_TEST_MQTT_ADMIN_PASSWORD` | Mosquitto 2 with the dynamic security plugin for `internal/broker`'s ACL test. Without them the test is skipped. With the Compose stack running, use the `COLDTRACE_MQTT_*` values from `.env`. |

## Integration tests

`internal/store/store_integration_test.go` is behind the `integration` build
tag. By default it starts `timescale/timescaledb:2.32.1-pg17` (the same image
as `compose.yaml`) with testcontainers-go, so Docker must be running. Without
Docker, point `COLDTRACE_TEST_DATABASE_URL` at a throwaway PostgreSQL 17
database; migrations enable TimescaleDB only when the extension is available.

`internal/broker/broker_integration_test.go` (same tag) provisions two
devices on a real Mosquitto broker and checks that a device can publish
only to its own topics, cannot subscribe, cannot connect with another
client ID or a wrong password, and is disconnected and locked out once
removed. It is skipped unless `COLDTRACE_TEST_MQTT_URL` is set.

## Continuous integration

`.github/workflows/ci.yml` runs on every push to `main` and on pull requests:

| Job | Steps |
|---|---|
| Go | `go mod verify`, `go mod tidy -diff`, `go vet` (with and without the `integration` tag), golangci-lint, `go test -race`, integration tests on TimescaleDB via testcontainers |
| sqlc generated code | `sqlc diff`, so generated code always matches the queries |
| SvelteKit | `npm ci`, svelte-check (warnings fail), Vitest, production build |
| Compose stack and migrations | `make infra`, migrate up → down to 0 → up, `make seed` twice, device ACL test on the Compose broker, then health check, demo sign-in and a device registration on the built API; `readings` is a hypertable; the ingestor and 5 simulated sensors with duplicates, reordering and gaps store every distinct reading exactly once, and a replay of the same stream stores nothing new |
| Staging Terraform and images | `terraform fmt`/`validate`/`test` in `infra/staging` (mocked providers, no cloud account), builds the `go`, `broker` and `web` Dockerfile targets, checks every binary is in the Go image, staging refuses an unencrypted database URL, the broker starts with its admin account and the dashboard answers `/healthz` |

`.github/workflows/staging-images.yml` (manual) builds the same three targets
and pushes them to GHCR tagged with the commit SHA; deploying is described in
[docs/operations/staging.md](operations/staging.md).

## Architecture (current state)

```mermaid
flowchart LR
    subgraph host[Developer machine]
        WEB[SvelteKit dashboard<br/>127.0.0.1:5173]
        API[Go API cmd/api<br/>127.0.0.1:8080]
        MIG[cmd/migrate]
        ING[cmd/ingestor]
        EV[cmd/evaluator]
        AL[cmd/alerter]
        SIM[cmd/simulator]
    end
    subgraph compose[Docker Compose]
        DB[(PostgreSQL 17 + TimescaleDB<br/>127.0.0.1:5432)]
        MQ[Mosquitto<br/>127.0.0.1:1883]
    end
    WEB -- server-side fetch /api/v1/health --> API
    MIG -- goose migrations --> DB
    API -- users, sessions, memberships, devices,<br/>signed gateway backfill batches --> DB
    API -- dynamic security commands<br/>(per-device client + role) --> MQ
    SIM -- register devices --> API
    SIM -- QoS 1, one client per device,<br/>own topics only --> MQ
    MQ -- readings, QoS 1 --> ING
    ING -- COPY + ON CONFLICT DO NOTHING,<br/>then PUBACK --> DB
    EV -- readings up to the watermark → rule engine;<br/>evaluations, alerts, outbox events --> DB
    API -- acknowledge / resolve alerts --> DB
    AL -- escalation timers; outbox → notify jobs<br/>(retries, dead-letter) → log or .eml sandbox --> DB
    API -- pipeline health: lag, counters,<br/>jobs, quiet sensors --> DB
    OTEL[OTLP collector<br/>optional]
    ING & EV & AL & API -. metrics + traces,<br/>COLDTRACE_OTEL=otlp .-> OTEL
```

The target architecture, with the evaluator and worker, is in the
[README](../README.md#architecture). [ADR 0001](adr/0001-one-go-module-several-binaries.md)
explains why every binary lives in one Go module.

## Troubleshooting

- **`No .env found`**: run `cp .env.example .env` and set a password.
- **Port already in use**: change `POSTGRES_PORT`, `MQTT_PORT` or
  `COLDTRACE_HTTP_ADDR` in `.env`, and update `COLDTRACE_DATABASE_URL` /
  `COLDTRACE_API_URL` to match. The dashboard port is fixed at 5173 in
  `web/vite.config.ts`.
- **`-race requires cgo`**: install a C compiler, or use `make test`.
- **Dashboard shows the API as unreachable**: check that `make api` is running
  and that `COLDTRACE_API_URL` points at it.
