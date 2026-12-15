# Role matrix

Roles are granted per organization (`memberships.roles`); a member may hold
several. The API checks the permission on every request
(`internal/auth/roles.go`); the dashboard uses roles only to hide navigation.
`internal/auth/roles_test.go` spells out every cell below, so a change to the
matrix fails that test until both are updated.

| Permission | dispatcher | quality_reviewer | site_manager | auditor | device_admin |
|---|:-:|:-:|:-:|:-:|:-:|
| `org:read` — see the organization | ✅ | ✅ | ✅ | ✅ | ✅ |
| `members:read` — list members and their roles | — | — | ✅ | ✅ | ✅ |
| `devices:read` — list devices, calibration state | ✅ | ✅ | ✅ | ✅ | ✅ |
| `devices:write` — register and revoke devices | — | — | — | — | ✅ |
| `profiles:read` — product profiles and their versions | ✅ | ✅ | ✅ | ✅ | — |
| `profiles:write` — create profiles, add limit versions | — | ✅ | — | — | — |
| `shipments:read` — shipments, legs, pinned profile, history, sensor assignments, readings | ✅ | ✅ | ✅ | ✅ | — |
| `shipments:write` — create, start, deliver and cancel shipments; assign sensors and end assignments | ✅ | — | — | — | — |
| `shipments:close` — close delivered shipments | — | ✅ | — | — | — |
| `alerts:read` — alerts, their history and escalation level | ✅ | ✅ | ✅ | ✅ | — |
| `alerts:acknowledge` — acknowledge an open alert (stops escalation) | ✅ | ✅ | ✅ | — | — |
| `alerts:resolve` — resolve an alert with a note | — | ✅ | ✅ | — | — |
| `cases:read` — case files and their evidence snapshots | — | ✅ | ✅ | ✅ | — |
| `cases:create` — open a case (freezes the shipment's evidence) | — | ✅ | ✅ | — | — |
| `cases:dispose` — record the case's one QA disposition (release, quarantine, reject), re-entering the password | — | ✅ | — | — | — |
| `summaries:request` — ask the model for an incident summary draft of a case | — | ✅ | ✅ | — | — |
| `summaries:review` — accept or dismiss an AI summary draft | — | ✅ | — | — | — |
| `pipeline:read` — pipeline health: ingest lag, dropped readings, evaluator, notification queue, stale sensors | ✅ | — | ✅ | — | ✅ |
| `pipeline:manage` — retry a dead-lettered notification job | — | — | ✅ | — | — |

## Routes

| Route | Guard |
|---|---|
| `POST /api/v1/auth/login` | none (rate-limited: 10 failures per email per 15 min → 429) |
| `GET /api/v1/auth/session` | session |
| `POST /api/v1/auth/logout` | session + CSRF |
| `GET /api/v1/orgs/{org}/members` | session + membership + `members:read` |
| `GET /api/v1/orgs/{org}/devices` | session + membership + `devices:read` |
| `GET /api/v1/orgs/{org}/devices/{id}` | session + membership + `devices:read` |
| `POST /api/v1/orgs/{org}/devices` | session + CSRF + membership + `devices:write` |
| `POST /api/v1/orgs/{org}/devices/{id}/revoke` | session + CSRF + membership + `devices:write` |
| `GET /api/v1/orgs/{org}/profiles` | session + membership + `profiles:read` |
| `GET /api/v1/orgs/{org}/profiles/{id}` | session + membership + `profiles:read` |
| `POST /api/v1/orgs/{org}/profiles` | session + CSRF + membership + `profiles:write` |
| `POST /api/v1/orgs/{org}/profiles/{id}/versions` | session + CSRF + membership + `profiles:write` |
| `GET /api/v1/orgs/{org}/shipments?status=&limit=&cursor=` | session + membership + `shipments:read` |
| `GET /api/v1/orgs/{org}/shipments/{id}` | session + membership + `shipments:read` |
| `POST /api/v1/orgs/{org}/shipments` | session + CSRF + membership + `shipments:write` |
| `POST /api/v1/orgs/{org}/shipments/{id}/start` · `/deliver` · `/cancel` | session + CSRF + membership + `shipments:write` |
| `POST /api/v1/orgs/{org}/shipments/{id}/close` | session + CSRF + membership + `shipments:close` |
| `GET /api/v1/orgs/{org}/shipments/{id}/readings?resolution=&from=&to=` | session + membership + `shipments:read` |
| `POST /api/v1/orgs/{org}/shipments/{id}/assignments` | session + CSRF + membership + `shipments:write` |
| `POST /api/v1/orgs/{org}/shipments/{id}/assignments/{assignment}/end` | session + CSRF + membership + `shipments:write` |
| `GET /api/v1/orgs/{org}/alerts?status=&shipmentId=&limit=&cursor=` | session + membership + `alerts:read` |
| `GET /api/v1/orgs/{org}/alerts/{id}` | session + membership + `alerts:read` |
| `POST /api/v1/orgs/{org}/alerts/{id}/acknowledge` | session + CSRF + membership + `alerts:acknowledge` |
| `POST /api/v1/orgs/{org}/alerts/{id}/resolve` | session + CSRF + membership + `alerts:resolve` |
| `GET /api/v1/orgs/{org}/board` | session + membership + `shipments:read` |
| `GET /api/v1/orgs/{org}/stream` (Server-Sent Events) | session + membership + `shipments:read`, re-checked every heartbeat |
| `GET /api/v1/orgs/{org}/cases?shipmentId=&limit=` | session + membership + `cases:read` |
| `GET /api/v1/orgs/{org}/cases/{id}` · `/snapshot` | session + membership + `cases:read` |
| `POST /api/v1/orgs/{org}/cases` | session + CSRF + membership + `cases:create` |
| `GET /api/v1/orgs/{org}/cases/{id}/facts` · `/ai-drafts` | session + membership + `cases:read` (unverified snapshot → 409 `snapshot_not_verified`) |
| `POST /api/v1/orgs/{org}/cases/{id}/ai-drafts` | session + CSRF + membership + `summaries:request` (model off → 503 `ai_disabled`, outage → 503 `model_unavailable`, daily budget → 429 `ai_budget_exhausted`) |
| `GET /api/v1/orgs/{org}/cases/{id}/disposition` | session + membership + `cases:read` (none yet → 404 `no_disposition`) |
| `POST /api/v1/orgs/{org}/cases/{id}/disposition` | session + CSRF + membership + `cases:dispose` + the caller's password in the body (wrong → 403 `reauthentication_failed`, too many wrong (sign-in limiter: 10 per 15 min) → 429; another snapshot hash → 409 `snapshot_mismatch`; second decision → 409 `disposition_exists`) |
| `GET /api/v1/orgs/{org}/cases/{id}/report.csv` | session + membership + `cases:read` (unverified snapshot → 409 `snapshot_not_verified`) |
| `POST /api/v1/orgs/{org}/cases/{id}/ai-drafts/{draft}/accept` · `/dismiss` | session + CSRF + membership + `summaries:review` (decided or rejected draft → 409 `draft_not_reviewable`) |
| `GET /api/v1/orgs/{org}/pipeline` | session + membership + `pipeline:read` |
| `POST /api/v1/orgs/{org}/pipeline/jobs/{id}/retry` | session + CSRF + membership + `pipeline:manage` (another organization's job → 404, not dead → 409 `job_not_dead`) |

## Answers

| Situation | Status | `code` |
|---|---|---|
| No cookie, or the session is unknown, revoked, idle or expired | 401 | `unauthenticated` |
| State-changing request without the session's `X-CSRF-Token` | 403 | `csrf_failed` |
| Not a member of `{org}`, or `{org}` does not exist | 404 | `not_found` |
| Member without the permission | 403 | `forbidden` |
| Device, profile, shipment or alert of another organization, or a malformed ID | 404 | `not_found` |
| Shipment on a profile of another organization | 422 | `validation_failed` (`profileId`) |
| Lifecycle action from a status that does not allow it (skipped step, final status) | 409 | `invalid_transition` + `current` |
| `version` / `baseVersion` older than the stored one (another tab changed it) | 409 | `stale_version` + `current` |
| Sensor of another organization, a gateway or a revoked sensor | 422 | `validation_failed` (`deviceId`) |
| Sensor already assigned during part of the period (any shipment of the organization) | 409 | `assignment_overlap` + `conflicts` |
| Assignment to a delivered, closed or canceled shipment | 409 | `shipment_not_assignable` |
| Ending an assignment that already ended or was withdrawn | 409 | `assignment_ended` |
| Case for an alert that already has one | 409 | `case_exists` + `caseId` |
| Case for a shipment or alert of another organization (or an alert of another shipment) | 422 | `validation_failed` (`shipmentId` / `alertId`) |

Non-members and unknown organizations get the same answer, so organization
slugs cannot be probed. Device, profile and shipment lookups always filter by
the organization in the path, so an ID from another organization is simply
not found. In the database, versions, shipments, legs and events reference
their parents together with `org_id`, so a row can never point across
organizations.

## Shipment lifecycle

`planned → in_transit → delivered → closed`, or `planned → canceled` (a
reason is required). `closed` and `canceled` are final. Every action sends
the shipment `version` the caller saw; the change and its entry in the
append-only `shipment_events` log are written in one transaction. The same
moves are enforced by the `shipments_guard` trigger, so no client can skip a
step. A shipment pins the profile version that was current when it was
created; new profile versions apply to new shipments only.

## Sensor assignments

A reading belongs to a shipment only while its sensor is assigned to that
shipment: `measured_at` inside the assignment's half-open period
`[from, to)`. `device_assignments` has an exclusion constraint
(`btree_gist`) so one device can never hold two overlapping active periods,
whichever client writes them; the API answers `assignment_overlap` with the
assignment in the way. A period may start at most 5 minutes in the past, so
readings already stored never move to another shipment afterwards. Ending
an assignment before it starts withdraws it (kept for the record, no longer
blocking the device); otherwise its end moves to now. Delivering or
canceling a shipment ends every period still running in the same
transaction. The `device_assignments_guard` trigger keeps the device,
shipment and start fixed, only lets the end move earlier and refuses
deletes.
