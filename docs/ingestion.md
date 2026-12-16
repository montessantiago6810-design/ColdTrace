# Ingestion

Readings reach ColdTrace in two ways:

- **Live, over MQTT.** Each device publishes one reading per message on its
  own topic; `cmd/ingestor` batches them into the database
  ([setup](setup.md#readings-from-the-simulator) explains how to
  run it).
- **Backfill, over HTTPS.** A gateway that lost connectivity posts its
  buffered readings in signed batches to `POST /api/v1/ingest/backfill`.

Both paths use the same payload validation (`internal/ingest/reading.go`)
and the same idempotent batch write (`internal/store/readings.go`).

## Guarantees

| Guarantee | How |
|---|---|
| Every distinct reading is stored at most once | Unique key `(device_id, seq, measured_at)`; every write is `INSERT … ON CONFLICT DO NOTHING` |
| A reading the device sent is stored at least once, unless it is invalid | MQTT messages are acknowledged only after the batch commits (QoS 1, persistent session); a backfill response is sent only after the commit, and a gateway resends the same batch on any failure |
| Order does not matter | Nothing depends on arrival order; readings are queried by `measured_at` |
| Duplicates are harmless | Within a batch, across batches, across MQTT and backfill: all hit the same key |
| A device only writes its own organization's data | MQTT: the topic names org and device, the broker ACL lets each device publish only on its own topics, and the write joins on active devices of that org. Backfill: the org comes from the signing gateway; readings of devices outside it are refused |
| Revoked devices stop writing | The write joins on `devices.status = 'active'` in the same transaction; a revoked gateway's signature is refused |
| A bad reading never blocks good ones | Validation is per reading; refused readings are counted (MQTT) or listed by index (backfill) |
| Clock skew is kept, not corrected | `measured_at` is the device clock, `received_at` the server clock; readings up to 24 h ahead are stored and flagged later by the evaluator |

What is **not** guaranteed: a reading refused by validation is gone (MQTT
acks it, because a redelivery would fail the same way). A sequence number
reused at the same `measured_at` after a device reset is treated as a
duplicate.

## Payload schema

One reading, as published on
`coldtrace/v1/orgs/<org-id>/devices/<device-id>/readings`:

```json
{"seq": 18234, "measuredAt": "2027-03-04T14:05:00Z", "tempCMilli": 8420, "doorOpen": true, "batteryPct": 71}
```

| Field | Type | Rule |
|---|---|---|
| `seq` | integer, required | ≥ 0; the device's message counter |
| `measuredAt` | string, required | RFC 3339 with an offset; stored in UTC, truncated to microseconds |
| `tempCMilli` | integer, required | milli-degrees Celsius, −100000 to 100000 |
| `doorOpen` | boolean, optional | |
| `batteryPct` | integer, optional | 0 to 100 |

At most 1 KiB per reading; unknown fields, fractional numbers and trailing
data are refused. Field names must be spelled exactly as above and appear
once: `{"seq":1,"seq":2}` is refused with `duplicate_field`, `"SEQ"` or
`"Seq"` with `malformed_json`, so no other JSON parser (a gateway, a proxy,
an auditor's script) can read a stored reading differently. The same holds
for the backfill body and each of its readings. `measuredAt` may be at most 24 h ahead of the server
clock, and at most 30 days old live or 90 days old in a backfill batch.

Refusal codes: `too_large`, `malformed_json`, `duplicate_field`,
`missing_field`, `out_of_range`, `invalid_time`, and for backfill
`unknown_device`. The ingestor logs the code and device ID, never the
payload; an unknown field is named only when it is short printable ASCII.
A message on a topic that is not a readings topic (which the ACLs should
make impossible) is acknowledged and dropped, logged with the topic's length
and a SHA-256 prefix, not its text.

## Gateway backfill

```http
POST /api/v1/ingest/backfill
Content-Type: application/json
X-ColdTrace-Device: <gateway device id>
X-ColdTrace-Timestamp: <unix seconds>
X-ColdTrace-Signature: v1=<hex>

{"readings": [
  {"deviceId": "<sensor id>", "seq": 41, "measuredAt": "2027-03-04T14:12:00Z", "tempCMilli": 8710},
  {"deviceId": "<gateway id>", "seq": 7,  "measuredAt": "2027-03-04T14:10:00Z", "tempCMilli": 6200, "batteryPct": 64}
]}
```

- Only devices registered as `gateway` may sign. A batch may carry readings
  of the gateway itself and of any active device of the same organization.
- Up to 1,000 readings and 256 KiB per batch. Readings may be in any order
  and may repeat.
- The signature is
  `HMAC-SHA256(key, "v1:" + deviceId + ":" + timestamp + ":" + body)`
  over the exact body bytes, where `key` is the raw 32-byte SHA-256 of the
  device secret returned at registration. The timestamp must be within
  5 minutes of the server clock.

Signing with the shell, for testing:

```sh
key=$(printf '%s' "$SECRET" | openssl dgst -sha256 -hex | awk '{print $NF}')
ts=$(date +%s)
sig=$(printf 'v1:%s:%s:%s' "$GATEWAY_ID" "$ts" "$(cat batch.json)" |
  openssl dgst -sha256 -mac HMAC -macopt "hexkey:$key" -hex | awk '{print $NF}')
curl -sS http://127.0.0.1:8080/api/v1/ingest/backfill \
  -H 'Content-Type: application/json' -H "X-ColdTrace-Device: $GATEWAY_ID" \
  -H "X-ColdTrace-Timestamp: $ts" -H "X-ColdTrace-Signature: v1=$sig" \
  --data-binary @batch.json
```

(`$(cat …)` drops a trailing newline; sign exactly the bytes you send.)

### Responses

| Status | Code | Meaning | Gateway should |
|---|---|---|---|
| 200 | | Batch processed; see the body | Drop the batch from its buffer |
| 400 | `invalid_batch` | Not a JSON object with 1–1,000 readings | Fix the sender |
| 401 | `invalid_signature` | Missing, malformed, stale or wrong signature; unknown, revoked or non-gateway device (one answer for all) | Check clock and credentials |
| 413 | `body_too_large` | Over 256 KiB | Split the batch |
| 415 | `unsupported_media_type` | Not `application/json` | Fix the sender |
| 503 | `busy` | Too many batches in progress (`Retry-After: 1`) | Resend the same batch later |
| 503 | `storage_unavailable` | Database error, nothing stored (`Retry-After: 5`) | Resend the same batch later |

The 200 body:

```json
{"received": 28, "inserted": 25, "duplicates": 1, "droppedRevoked": 0,
 "rejected": [{"index": 26, "code": "unknown_device", "field": "deviceId"},
              {"index": 27, "code": "invalid_time", "field": "measuredAt"}]}
```

`rejected` lists refused readings by their position in the batch; resending
them will not help. `droppedRevoked` counts readings of a device revoked
while the batch was being written.

Signature failures are checked before the body is parsed, so an
unauthenticated caller learns nothing about the batch. Resending a batch is
always safe: the readings already stored count as duplicates.

### Backpressure

The API writes at most four backfill batches at a time per instance; more
get `503 busy` at once instead of queueing. The MQTT ingestor pushes back by
blocking its broker callback while its queue (twice the batch size) is
full, so the broker holds the unacknowledged messages.

## Tests

| What | Where |
|---|---|
| Payload validation, boundaries, time normalization | `internal/ingest/reading_test.go` |
| Abuse: duplicate and case-variant field names, device text kept out of errors, hostile bodies (deep nesting, NaN, BOM, UTF-16, leap seconds, size limit), `FuzzDecode` (no panic, known codes, accepted readings in range and stable through their canonical form) | `internal/ingest/abuse_test.go` |
| Malformed MQTT: junk payloads and topics acknowledged once, counted, never stored or logged as text; messages arriving during shutdown stay unacknowledged | `internal/ingest/mqtt_abuse_test.go` |
| Chaos: 8 seeds × repeated kills of the ingestor while 30 % of writes fail and a QoS 1 broker redelivers → never acked before commit, each message acked once, every distinct reading stored once | `internal/ingest/chaos_test.go` |
| Credential reuse on Mosquitto: a copy takes over the device's session (never both connected), another client ID is refused, revocation closes live sessions | `internal/broker/credential_reuse_integration_test.go` |
| Batching, ack after commit, retries, backpressure, shutdown | `internal/ingest/ingestor_test.go` |
| Signature scheme, header parsing, per-reading backfill validation, ownership, idempotence | `internal/ingest/backfill_test.go` |
| Backfill endpoint: outage replay (reordered, duplicates, skew, offsets, resend), refusals one by one, authentication, request shape, storage failure, revocation during the write, `busy` | `internal/api/backfill_test.go` |
| Idempotent write, foreign/revoked devices, 8 concurrent redeliveries, constraints, backfill store on PostgreSQL | `internal/store/*_integration_test.go` |

## Throughput

Measured on 2026-12-03 on the development VPS: 4 vCPUs (AMD Ryzen 9 5950X
host), 11 GiB RAM, SSD, Go 1.26.11, PostgreSQL 17.6 (plain table, no
TimescaleDB, default settings, `fsync` on, database on the same host).

| Benchmark | Result |
|---|---|
| `BenchmarkDecode` — one MQTT payload | ≈ 2.4 µs, 14 allocations |
| `BenchmarkParseBackfill1000` — a full 1,000-reading batch (≈ 115 KiB) | ≈ 3.4 ms |
| `BenchmarkWriteBatch` — 500 new readings per transaction | ≈ 15–16 ms per batch, **≈ 30,000–33,000 readings/s** on one connection |

Reproduce:

```sh
go test -run '^$' -bench . ./internal/ingest/
COLDTRACE_TEST_DATABASE_URL=postgres://… go test -tags integration -run '^$' \
  -bench WriteBatch -benchtime 200x ./internal/store/
```

The [charter](charter.md) asks for a sustained local rate of 5,000
readings/s. The database write alone is well above that on one connection,
but this is not yet an end-to-end measurement: MQTT delivery and the broker
are not part of the write benchmark, and the hypertable with compression,
larger tables and a remote database will be slower. A sustained run of the
simulator through Mosquitto and the ingestor is still to be measured.
