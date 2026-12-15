# Shipments, profiles and sensor assignments

How ColdTrace decides which limits apply to a shipment and which readings
belong to it. Code: `internal/shipments` (rules), `internal/store`
(queries), migrations `00004`–`00006`. Who may do what is in
[security/role-matrix.md](security/role-matrix.md).

## Product profiles

A product profile (`VAX`, `INSULIN-2-8`, …) holds the limits the rule
engine applies to a shipment:

| Field | Unit | Rule |
|---|---|---|
| `minCMilli`, `maxCMilli` | milli-°C | −100,000 to 100,000, min < max |
| `maxExcursionMin` | minutes | 0 to 43,200 (30 days), ≤ `maxCumulativeMin` |
| `maxCumulativeMin` | minutes | 0 to 43,200 |
| `mktLimitCMilli` | milli-°C | optional, between min and max; absent = no MKT rule |
| `activationEnergyJPerMol` | J/mol | 20,000 to 300,000, default 83,144 (ΔH/R ≈ 10,000 K) |

Temperatures are integers in milli-degrees, like `readings.temp_c_milli`, so
no limit is ever compared through a float.

**Profiles are versioned, never edited.** Changing a limit adds version
N + 1 (`POST …/profiles/{id}/versions` with `baseVersion` = N; someone else
adding a version first gives `409 stale_version`, the same limits again
gives `409 unchanged`). Rows in `product_profile_versions` can't be updated
or deleted (trigger).

**A shipment pins one version.** It records `(profile_id, profile_version)`
when it's created, using the latest version at that moment. Later versions
don't touch it: a shipment that's moving, or was already judged, keeps the
rules it was planned with. The `shipments_guard` trigger refuses to change
the pin once the shipment has left `planned`.

## Shipment lifecycle

```
planned ──start──▶ in_transit ──deliver──▶ delivered ──close──▶ closed
   │
   └──cancel (reason)──▶ canceled
```

- Every action names the version it was based on; a stale one gives
  `409 stale_version`, an action not allowed in the current status
  `409 invalid_transition` (both with `current`). There is no way back and
  no skipping: the trigger accepts only the moves above, each with
  version + 1, and the status CHECK ties every status to exactly its
  timestamps.
- `start`/`deliver`/`cancel` need `shipments:write` (dispatcher),
  `close` needs `shipments:close` (quality reviewer).
- Each action appends a row to `shipment_events`; the route
  (`shipment_legs`, sites only) is written with the shipment and never
  changed.

## Sensor assignments

A reading belongs to a shipment when its sensor was assigned to that
shipment at the reading's `measured_at`:

- Periods are half-open `[from, to)`; `to` may be open ("until delivered").
  Two periods of one sensor that meet (`to` of one = `from` of the next)
  don't overlap, so a sensor can move straight from one shipment to the next.
- **One sensor, one place.** The database refuses two active periods of the
  same sensor that overlap, across all shipments (`btree_gist` exclusion
  constraint `device_assignments_no_overlap`). The API answers
  `409 assignment_overlap` with the conflicting periods.
- Only active sensors of the same organization, only `planned` or
  `in_transit` shipments (`409 shipment_not_assignable`), at most 50
  periods per shipment, a closed period at most 90 days.
- **No rewriting the past.** A period may start at most 5 minutes before
  now, so readings already stored never move to another shipment. Ending a
  period only moves `to` earlier; a period ended before it started becomes
  `withdrawn` and no longer counts or blocks the sensor. Withdrawn is final,
  and assignments are never deleted.
- Delivering or canceling a shipment ends its open periods at that moment
  (and withdraws future ones) in the same transaction.

## Listing and filtering

`GET …/shipments` lists one organization's shipments newest first (keyset
`cursor`, `limit` 1–200). The filter is a fixed allowlist of query
parameters, all optional and combined with AND (`internal/shipments.Query`):

| Parameter | Matches |
|---|---|
| `status` | `planned`, `in_transit`, `delivered`, `closed`, `canceled` |
| `mode` | any leg with `road`, `air`, `sea` or `rail` |
| `origin`, `destination` | any leg's site, whole name, trimmed, case-insensitive (≤120 characters, no control or format characters) |
| `plannedFrom`, `plannedTo` | planned start on or after / on or before these UTC dates (`YYYY-MM-DD`, inclusive, at most 366 days apart) |
| `alert` | at least one alert of this rule kind (`threshold`, `excursion_duration`, `cumulative_duration`, `data_gap`, `mean_kinetic_temperature`) or of any rule (`any`), whatever its status |

Invalid values answer `422 validation_failed` with the fields. The
dashboard's list page keeps the filter in its URL; a link with invalid
values drops them and says so. Free-text requests ("reefer shipments to Site
B yesterday with gaps") become this filter through
[natural-language filters](ai/shipment-filters.md).

## Readings and rollups

`GET …/shipments/{id}/readings?resolution=auto|raw|1m|15m&from&to` returns
one series per assigned sensor, only with readings inside that sensor's
periods. `auto` gives raw readings for windows up to 6 hours, 1-minute
buckets up to 7 days and 15-minute buckets beyond. A bucket has min, max,
average (rounded half away from zero), the number of readings and how many
had the door open. Buckets start at whole minutes / quarter hours (UTC).

Buckets come from two per-device rollups (migration `00006`):

| Rollup | With TimescaleDB | Without |
|---|---|---|
| `readings_1m` | continuous aggregate over `readings` | view |
| `readings_15m` | continuous aggregate over `readings_1m` | view |

Both keep `min_milli`, `max_milli`, `sum_milli` and `n` rather than an
average, so parts of a bucket can be combined exactly.

A rollup bucket covers every reading of the device in that bucket, but a
shipment only owns the readings inside its periods. So the query reads
from the rollup only the buckets that lie entirely inside the requested
window and inside one period; a bucket cut by the window or by a period
bound (a sensor assigned at 10:07:20, or handed over mid-bucket) is computed
from the raw readings of the part the shipment owns, then merged. The result
equals grouping the raw readings directly; the integration test
`TestRollupReadingsMatchRawReadings` checks that bucket for bucket.

Freshness with TimescaleDB:

- Real-time aggregation is on, so buckets newer than the last refresh are
  computed from the readings on read: new MQTT readings show at once.
- Refresh policies re-materialize the last 92 days (backfills reach back
  90): `readings_1m` every minute, `readings_15m` every 5 minutes. A
  gateway backfill of readings older than the last refresh appears in
  1-minute buckets after the next refresh (≤ 1 minute) and in 15-minute
  buckets after the one after that (≤ 5 minutes). Raw readings are
  never late.

Without TimescaleDB (tests, small local databases) the rollups are plain
views computed on read: always current, slower on large tables.
