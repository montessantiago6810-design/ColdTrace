# QA dispositions and shipment reports

A case file freezes a shipment's evidence in a hashed snapshot
([threat model T24](../security/threat-model.md)). This page covers what
happens next: the quality reviewer's disposition of the product and the
shipment report computed from the snapshot.

## Disposition

One decision per case, recorded by a quality reviewer (`cases:dispose`):

| Decision | Meaning |
|---|---|
| `release` | The product may be used. |
| `quarantine` | The product is held until further testing or a stability assessment. |
| `reject` | The product must not be used. |

`POST /api/v1/orgs/{org}/cases/{id}/disposition`

```json
{ "decision": "quarantine", "rationale": "…", "snapshotSha256": "<the case's snapshot hash>", "password": "…" }
```

The API checks, in this order, and refuses without touching the password:

1. the fields (decision, 1–2,000 character rationale without control
   characters, a 64-character hex hash) → 422 `validation_failed`;
2. the case exists in the organization → 404;
3. the stored snapshot still matches its hash → 409 `snapshot_not_verified`;
4. `snapshotSha256` is the case's snapshot, i.e. the reviewer decided on the
   evidence that is stored → 409 `snapshot_mismatch`;
5. the case has no disposition yet → 409 `disposition_exists`.

Only then is the password checked again (step-up). A wrong password is
403 `reauthentication_failed` and counts against the sign-in limiter under a
per-user key (429 `too_many_attempts` when exhausted). The password is never
stored, echoed or logged.

### The record

Rows of `case_dispositions` (migration 00012) are never changed or deleted.
The database also enforces:

- one disposition per case (unique `case_id`; concurrent decisions end with
  one row and `disposition_exists` for the rest);
- `(org_id, case_id, snapshot_sha256)` references the case **with** its
  snapshot hash, so a record cannot name other evidence;
- `reauthenticated_at ≤ decided_at ≤ reauthenticated_at + 5 min`.

`record_sha256` is the SHA-256 of this text (UTF-8, `\n` line ends, times in
RFC 3339 UTC with nanoseconds, the rationale last because it may contain line
breaks):

```
coldtrace-disposition/1
id:<uuid>
org:<uuid>
case:<uuid>
snapshot:<snapshot sha256>
decision:<decision>
decidedBy:<user uuid>
decidedAt:<time>
reauthenticatedAt:<time>
rationale:<rationale>
```

Every read recomputes it; `recordIntact: false` (and a warning on the case
page) means a stored field no longer matches.

## Shipment report (CSV)

`GET /api/v1/orgs/{org}/cases/{id}/report.csv` (`cases:read`; the dashboard
links it from the case page). It is computed only from the verified snapshot
(409 `snapshot_not_verified` otherwise) and the disposition, so anyone with
the snapshot can reproduce it.

For each sensor the rule engine runs again over the frozen readings: window
= the assignment period up to the capture time, gap threshold = the one of
the stored evaluation (3 minutes when the sensor had none). When the profile
has no MKT limit the MKT is still computed and reported as `no_limit`.

The file has four blocks, separated by an empty line, each with a header row:

| Block | Columns |
|---|---|
| Summary | `section, field, value` — report format `coldtrace-shipment-report/1`, generation time, engine version; case reference, title, snapshot hash, capture time; shipment and profile; the disposition or `pending` |
| Sensors | `sensor_serial, sensor_name, from, to, gap_threshold_min, readings, min_c, max_c, time_above_s, time_below_s, time_out_of_range_s, max_possible_out_of_range_s, gap_s, mkt_c, mkt_result` |
| Rule results | `sensor_serial, rule_id, result, reason` |
| Readings | `sensor_serial, measured_at, seq, temp_c, door_open, range` (`in`, `high`, `low`) |

Temperatures are °C and durations seconds, both with exactly three decimals;
times are RFC 3339 UTC. Time out of range is the known time above plus below
the limits (sample and hold); `max_possible_out_of_range_s` adds the gaps next
to each excursion. Free text that starts like a spreadsheet formula (`=`,
`+`, `-`, `@`, tab, carriage return) is prefixed with `'`.

Not done yet: a PDF rendering of the report and CAPA drafts.
