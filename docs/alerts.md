# Alert lifecycle, escalation and notifications

The [evaluator](evaluator.md) opens one alert per episode. This page covers
what happens next: people acknowledge and resolve alerts, alerts nobody
acknowledged escalate on a timer, and `cmd/alerter` turns outbox events into
notifications. Code: `internal/alerts` (pure rules, relay, adapters),
`store.AlertStore` (migration `00008`), routes in `internal/api/alerts.go`.

```sh
make alert                        # escalation + notifications every COLDTRACE_ALERT_INTERVAL
go run ./cmd/alerter -once        # one pass, then exit
```

## Lifecycle

```mermaid
stateDiagram-v2
    [*] --> open: evaluator (alert.opened)
    open --> acknowledged: acknowledge (dispatcher, site manager, quality reviewer)
    open --> resolved: resolve with a note (site manager, quality reviewer)
    acknowledged --> resolved: resolve with a note
    resolved --> [*]
```

| Action | Who (`internal/auth/roles.go`) | Body | Rules |
|---|---|---|---|
| `POST /api/v1/orgs/{org}/alerts/{id}/acknowledge` | `alerts:acknowledge` | `{ "version": n, "note": "…" }` | Only from `open`. Note optional, ≤ 500 characters. Stops escalation |
| `POST /api/v1/orgs/{org}/alerts/{id}/resolve` | `alerts:resolve` | `{ "version": n, "note": "…" }` | From `open` or `acknowledged`. Note required (what was decided), ≤ 1,000 characters. Final |

- `version` is the alert version the caller loaded. It grows by one with
  every status change and nothing else, so a second tab gets
  **409 `stale_version`** with the `current` alert instead of overwriting
  someone else's decision. An action the status does not allow is
  **409 `invalid_transition`** (also with `current`).
- Notes are trimmed; control characters other than line breaks and tabs are
  refused (422 `validation_failed`, field `note`). Notes are never logged.
- Each action writes, in one transaction holding the alert's row lock: the
  new status and version, who and when, one `alert_events` history row, and
  an `alert.acknowledged` / `alert.resolved` outbox event.
- Alerts of another organization, and malformed IDs, are 404.
- `GET /api/v1/orgs/{org}/alerts?status=&shipmentId=&limit=&cursor=` lists
  alerts newest first (keyset cursor, ≤ 200 per page);
  `GET …/alerts/{id}` adds the history (`events`). Both need `alerts:read`.

Late data can still widen the episode of an acknowledged or resolved alert
(the evaluator matches it by overlap, see [evaluator.md](evaluator.md#alerts));
the lifecycle columns are not touched by that.

## Escalation

An alert nobody acknowledged moves up a level on a timer measured from
`opened_at`:

| Level | Reached | Notified roles |
|---|---|---|
| 0 | When the alert opens | dispatcher |
| 1 | `COLDTRACE_ALERT_ESCALATE_AFTER` step 1 (default 15 min) | dispatcher, site manager |
| 2 | Step 2 (default 1 h) | dispatcher, site manager, quality reviewer |

- Only `open` alerts escalate. Acknowledging or resolving stops it; the
  level reached is kept.
- Each pass locks due alerts one at a time (`FOR UPDATE SKIP LOCKED`) and
  raises each to the level its age calls for. Every level reached writes one
  `alert_events` row (`escalated`, no actor) and one `alert.escalated`
  outbox event. If the alerter was down long enough for both steps to pass,
  both levels are recorded and notified.
- **A level is reached once per alert**: the unique index
  `alert_events_level_once (alert_id, level)` refuses a second row, and the
  level is re-checked under the row lock. Repeated passes, restarts and
  several alerters running at once never escalate twice.
- The `alerts_guard` trigger keeps the level from going down and refuses
  escalation of an alert that is not open.
- `COLDTRACE_ALERT_ESCALATE_AFTER=off` disables escalation.

## Notifications

After each escalation pass `cmd/alerter` moves the pending `outbox_events`
into **notify jobs** and runs the due jobs (`internal/jobs`, migration
00010):

| Event | Notification |
|---|---|
| `alert.opened` | Level 0 roles |
| `alert.escalated` | The level's roles — skipped if the alert was acknowledged or resolved before the job ran |
| `shipment.post_close_data` | Quality reviewers (readings arrived after the close) |
| `alert.acknowledged`, `alert.resolved` | None (kept for the live stream) |

Recipients are the organization's enabled members holding any of the roles.

1. **Queue.** Unpublished events are claimed with `FOR UPDATE SKIP LOCKED`,
   oldest first; each becomes one `notify` job (dedupe key `outbox:<event
   id>`, payload = a copy of the event) and is marked published in the same
   transaction. An event therefore becomes exactly one job, even with
   several alerters.
2. **Run.** Due jobs are claimed under a lease (`lease_owner`,
   `lease_until`, default 2 min) and the attempt is counted. The handler
   builds the notification and hands it to the adapter (1 min timeout).
3. **Outcome.** Success → `succeeded`. A failure (database, adapter) →
   `queued` again after an exponential backoff of 30 s, 1 min, 2 min, … up
   to 30 min, with the error kept as one line in `last_error`. After
   `COLDTRACE_NOTIFY_MAX_ATTEMPTS` attempts (default 8, about 1 h of
   retries), or at once for errors no retry can fix (an event payload that
   does not decode, an alert that does not exist), the job is **dead**.
4. **Crash.** A worker that stops mid-job leaves an expired lease; the next
   claim takes the job over (a new attempt). An expired lease on the last
   attempt makes the job dead. A worker's late outcome after a takeover is
   refused (the lease belongs to someone else).

Delivery stays **at least once**: a handler that sent the message but died
before recording success is run again (the mailbox adapter overwrites the
same file). One undeliverable event no longer holds up the others, and dead
jobs are listed on the pipeline page (`GET …/pipeline`), where a site
manager can retry one (`POST …/pipeline/jobs/{id}/retry`: due now, at least
three more attempts, never fewer than it had left). An event with no
recipient (nobody holds the role) succeeds with a warning.

The `jobs` table guards itself: rows are never deleted, kind/dedupe
key/payload never change, attempts and the attempt limit only grow, a
succeeded job is final and a dead job can only go back to `queued`.

Adapters (`COLDTRACE_NOTIFY`):

| Value | What it does |
|---|---|
| `log` (default) | One log line per notification: event ID, type, subject, number of recipients. Addresses are not logged |
| `mailbox` | Email sandbox: one RFC 5322 file `<event id>.eml` per notification in `COLDTRACE_NOTIFY_MAILBOX_DIR` (directory 0700, files 0600). Nothing is sent. The `Message-ID` comes from the event and a repeated delivery replaces the same file, so redelivery yields one message |

Header values never contain line breaks (a shipment reference or display
name cannot add headers); display names are encoded with `net/mail`.

## Schema (migration 00008)

| Object | Purpose |
|---|---|
| `alerts.status` | `open`, `acknowledged`, `resolved`; `alerts_status_fields` ties each status to the timestamps it needs |
| `alerts.version` | +1 exactly with a status change (`alerts_guard`) |
| `acknowledged_by/_at`, `ack_note` | Written once |
| `resolved_by/_at`, `resolution_note` | Written once, note required; resolution is final |
| `escalation_level`, `escalated_at` | 0–2, only upwards, only while open |
| `alert_events` | Append-only history: `acknowledged`, `resolved` (actor, note), `escalated` (level, no actor); at most one of each status per alert and one row per level |

Migrating down to 00007 turns acknowledged and resolved alerts back into
open ones (the old schema has no other status) and drops the history.

## Tests

- `internal/alerts`: state machine, notes, cursor, escalation policy
  (boundaries, validation, catch-up), relay (recipients per level, skipped
  escalations, retries, no recipients), header injection, mailbox
  idempotency and permissions, worker order.
- `internal/api/alerts_test.go`: role checks, acknowledge → resolve, stale
  tab, final status, organization scoping, list paging and filters.
- `internal/store/alerts_integration_test.go` (PostgreSQL): four racing
  alerters raise a level once; catch-up after downtime; six racing
  acknowledgments → one wins; acknowledged alerts never escalate; guard
  trigger and CHECK refusals; two alerters queue the outbox once and
  deliver each job once into one mailbox with the right recipients.
- `internal/jobs`: backoff, error text, permanent errors, retries →
  dead-letter, panics and timeouts, lease takeover, lost leases, metrics.
- `internal/store/jobs_integration_test.go` (PostgreSQL): retry schedule,
  dead-letter, organization-scoped requeue, a missing alert dies at once,
  six workers claim six jobs once each, lease expiry and takeover, the
  `jobs` guard trigger and CHECKs.

## Known limits

- Only the alerter uses the job queue so far.
- Escalation steps are global, not per organization or product profile.
- Real email delivery (SMTP or a provider) is not implemented; the mailbox
  adapter is a sandbox.
