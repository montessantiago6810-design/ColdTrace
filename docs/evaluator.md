# Rule evaluator

`cmd/evaluator` runs the [rule engine](rules/catalog.md) continuously over the
readings of moving shipments and opens alerts. The pure parts (watermark,
windows, digests, alert matching) are in `internal/evaluator`; the
transactional work is `store.EvaluationStore` (migration `00007`).

```sh
make evaluate                          # every COLDTRACE_EVAL_INTERVAL
go run ./cmd/evaluator -once           # one pass, then exit
```

## What is evaluated

One evaluation covers one **device assignment**: a sensor's period on a
shipment (`device_assignments.valid_during`). Due assignments are the active
ones that have started and whose shipment is

| Shipment status | What happens |
|---|---|
| `planned`, `canceled` | Nothing |
| `in_transit`, `delivered` | Evaluated from the period start up to the watermark (or the period end) |
| `closed`, not finalized | One **final** evaluation over the whole period with the readings received up to `closed_at` |
| `closed`, finalized | Only post-close data is counted, for as long as a backfill could still deliver readings of the period (90 days after its end) |

The whole period is evaluated each time, not just the newest minutes: the
cumulative-time and MKT rules are defined over the whole period, and a late
reading can change any part of it.

## Watermark and lateness policy

The watermark of an assignment is the instant before which its readings are
taken as complete:

```text
watermark = max( min(newest measured_at, now) − allowed lateness,
                 now − idle timeout,
                 previous watermark )          truncated to the whole minute
```

- **Allowed lateness** (`COLDTRACE_EVAL_ALLOWED_LATENESS`, default 5 min):
  readings may arrive this much later than the newest one without being
  late. While a sensor reports normally the window ends this far behind it,
  so ordinary MQTT redelivery and reordering never shows up as a gap.
- **Idle timeout** (`COLDTRACE_EVAL_IDLE_TIMEOUT`, default 15 min): a sensor
  silent for longer no longer holds the watermark back. The window moves on
  with the server clock and the silence becomes a trailing gap, which the
  gap rule reports.
- The watermark never moves backwards and never passes the server clock,
  so a device clock running ahead cannot push the window into the future.
- Whole minutes: passes in the same minute see the same window, so an idle
  assignment is evaluated at most once a minute.

**Late readings** (measured inside the last evaluated window, received after
it) are not dropped: the next pass evaluates the period again with them and
records the evaluation with trigger `late_data` and the number of late
readings. This keeps happening until the shipment is closed.

**Post-close data**: after the close, one final evaluation (trigger `final`)
uses the readings received up to `closed_at`. Readings of the period
received later are never evaluated; they are counted in
`evaluation_states.post_close_readings`, and the first of them raises a
`shipment.post_close_data` outbox event for QA.

## What is stored

| Table | Contents |
|---|---|
| `evaluation_states` | One row per assignment: watermark, last window end, newest `received_at` seen, input and outcome digests, the current evaluation (JSON), counters, `final_at`, post-close count. Locked `FOR UPDATE` by each step, so concurrent evaluators never interleave on an assignment |
| `rule_evaluations` | Append-only. A row is written on the first evaluation, when the outcome changes, when late data arrived, and at the close. Each row has the engine version, the pinned profile version, the gap threshold, the window, the watermark, the trigger, the input digest and the full engine output |
| `alerts` | One row per episode (see below). Identity is immutable; the episode bounds only widen |
| `outbox_events` | `alert.opened` and `shipment.post_close_data`, written in the same transaction. Append-only except `published_at`, which a relay sets once |

A pass skips the engine entirely when the window end, the number of
readings in it and the newest `received_at` are unchanged. When the engine
runs but the **input digest** (engine version, profile pin, parameters,
window, readings) is unchanged, nothing is recorded. The **outcome digest**
leaves out what grows on every pass without changing a conclusion (window
end, the length of an open episode or trailing gap, the MKT value), so a
running excursion is recorded when it starts and when it crosses its limit,
not every minute.

## Alerts

Alerts come from breached results of `R-EXC-DUR`, `R-EXC-CUM`, `R-GAP` and
`R-MKT` (`R-THR` only marks readings, an indeterminate result is not an
alert):

| Rule | One alert per | Episode key |
|---|---|---|
| `R-EXC-DUR-n` | Episode over the limit | `high@<start>` / `low@<start>` |
| `R-GAP-n` | Gap | `gap@<from>` |
| `R-EXC-CUM-n`, `R-MKT` | Assignment | `window` |

`UNIQUE (assignment_id, rule_id, episode_key)` makes replays and restarts
find the existing alert. Late data can move an episode's start, split it or
merge it with a neighbor, and buffered readings shrink a gap, so the key
alone is not enough: a candidate also belongs to an existing alert of the
same rule and direction whose episode shares any instant with it. The alert
then widens to cover both (`episode_start` only moves earlier, `episode_end`
only later) and points at the latest evaluation. Time an alert already
covers never opens a second one.

Alerts stay open when later data shows the excursion or gap was shorter (or
not there): the evaluation history shows what changed. Acknowledgment and
escalation come next.

## Tests

- `internal/evaluator/policy_test.go`: watermark cases (idle advance,
  lateness, future clocks, monotonicity), windows, late-reading counting,
  digests, alert candidates and matching, a failing assignment not stopping
  a pass.
- `internal/store/evaluations_integration_test.go` (PostgreSQL): a sensor
  through a whole shipment: an excursion opens one alert and one outbox
  event; repeats and a restarted evaluator change nothing; four racing
  evaluators open nothing new; a late reading moves the episode start
  without a second alert; a silent sensor opens a gap alert that buffered
  readings later fill; the close makes one final evaluation; post-close
  readings are flagged once and never evaluated; losing the evaluator state
  and replaying opens nothing new. Plus `Due` and the append-only/immutable
  guards.

## Known limits

- Each evaluation reads the whole period's readings. That is fine for days
  of one-minute readings per sensor; incremental evaluation is future work.
- Alerts are not published anywhere yet: the outbox relay and the
  notification adapter come with acknowledgment and escalation.
