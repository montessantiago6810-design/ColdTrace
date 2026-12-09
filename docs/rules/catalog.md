# Rule catalog

Engine version: **`rules-1.0.0`** (`internal/rules`, MKT in `internal/mkt`). The engine is a pure function of one sensor's readings in a window, the profile version's limits and the evaluation parameters. Golden fixtures in `internal/rules/testdata/golden/` pin every rule below; they are written by hand from this catalog, never generated from the engine. Changes to a rule's meaning bump the engine version.

## Conventions

- **Units.** Temperatures are integer milli-degrees Celsius (`8420` = 8.42 °C). Durations are measured from `measured_at` timestamps, never by counting readings. All timestamps are UTC.
- **Range is inclusive.** A reading exactly at `min` or `max` is in range.
- **Window.** Half-open `[start, end)`: a reading exactly at the end belongs to the next window. Readings outside it are dropped and counted.
- **Ordering.** Rules run over readings sorted by `measured_at`, then `seq`. Duplicates `(seq, measured_at)` are removed before evaluation and counted, so shuffled or redelivered input gives the same evaluation.
- **Sample and hold.** A reading's temperature holds until the next reading, unless the two are further apart than the gap threshold; then the time between them is a gap.
- **Purity.** Rules are pure functions of (profile version, readings in the window, window bounds, engine version). No clock, no I/O, no randomness.
- **Results.** Every rule returns one of `within_limit`, `breached` or `indeterminate`, plus evidence (episode bounds, sequence range, values used).
- **Rule IDs.** Stable, uppercase, with the profile parameter as a suffix where it matters, for example `R-EXC-DUR-30` for a 30-minute limit.
- **Door events** are context on the evidence. They never excuse or suppress a result.

## Gaps

A gap is a stretch longer than the gap threshold (`> threshold`, so readings exactly one threshold apart are not a gap) with no reading: between two readings, from the window start to the first reading (`leading`), from the last reading to the window end (`trailing`), or the whole window when there are no readings. A leading stretch no longer than the threshold is neither a gap nor covered time. Gap time is unknown, never in range.

The threshold is the sensor's expected interval × k, in whole minutes. Default **k = 3** (`rules.DefaultParams`).

## Episodes

An episode is a run of consecutive readings out of range in the same direction with no gap between them. It starts at the `measured_at` of its first reading and ends at the next reading (back in range, or out of range the other way, which starts a new episode at the same instant). Highs (above `max`) and lows (below `min`) are separate episodes.

- If the window ends while the run is still going and no gap follows, the episode is **open** and runs to the window end.
- If a gap follows the run, the episode ends at its last reading and the gap is its `gapAfter`; a gap just before its first reading is its `gapBefore`.
- `maxPossible` = known duration + the lengths of `gapBefore` and `gapAfter`: the longest the excursion may really have lasted.

Each episode records its readings, seq range, peak (highest for highs, lowest for lows) and how many of its readings had the door open.

## Rules

| ID | Breached when | Indeterminate when (and not breached) | Reasons |
|---|---|---|---|
| `R-THR` | Any reading is outside `[min, max]` | The window has a gap | `reading_out_of_range`, `data_gap` |
| `R-EXC-DUR-{n}` | One episode's known duration is longer than `n` = `max_excursion_min` | An episode with a gap at a boundary has `maxPossible` > `n`, or any gap is longer than `n` (a whole excursion could hide in it) | `episode_over_limit`, `gap_at_episode_boundary`, `gap_longer_than_limit` |
| `R-EXC-CUM-{n}` | Total known episode time is longer than `n` = `max_cumulative_min` | Total + all gap time is longer than `n` | `total_over_limit`, `gaps_could_exceed_limit` |
| `R-GAP-{n}` | Any gap (`n` = threshold in minutes) | — | `gap_over_threshold` |
| `R-MKT` | MKT, rounded to whole m°C, is above `mkt_limit_c_milli` | Gap time exceeds the allowed share of the window (default **100 ‰**), or no reading covers any time | `mkt_over_limit`, `gap_share_over_limit`, `no_coverage` |

Limits are exclusive: a value *equal* to its limit is within. `R-MKT` is only evaluated when the profile has an MKT limit. Every result cites the episodes and gaps it depends on by index, plus the limit and the observed value.

`R-THR` is informational: it marks readings for the chart and does not open an alert on its own. Alerts come from `R-EXC-DUR`, `R-EXC-CUM`, `R-GAP` and `R-MKT`.

## Mean kinetic temperature

```text
T_mk = (ΔH / R) / −ln( Σ wᵢ · e^(−ΔH / (R · Tᵢ)) )
```

- `Tᵢ` in kelvin (°C + 273.15)
- `wᵢ` proportional to the time each reading covers under sample and hold, summing to 1 (uneven sampling is weighted, not averaged); gap time and a short lead-in are not covered
- `R` = 8.314462618 J/(mol·K) (CODATA 2018); default `ΔH` = 83.144 kJ/mol, so `ΔH/R` ≈ 10,000 K
- Computed in float64 with a log-sum-exp step (no underflow at −100 °C) and a fixed summation order, then rounded half away from zero to whole m°C before any comparison
- Reference values in `internal/mkt/testdata/reference.json` were computed independently with 60-digit decimal arithmetic, for example 1 h at 0 °C + 1 h at 20 °C → **14.816 °C**, 3 h at 2 °C + 1 h at 25 °C → **14.542 °C**
- `ΔH` is stored on each profile and printed in reports

## Late and suspicious data

- **Late readings.** The evaluator keeps a watermark (`max(measured_at)` minus an allowed lateness) and recomputes affected windows when late readings arrive before the shipment closes.
- **Post-close data.** Readings for a closed shipment are stored and flagged for QA; results are not silently changed.
- **Clock skew.** Readings with `measured_at` more than a tolerance ahead of `received_at` are flagged, and per-device drift is recorded.
- **Uncalibrated devices.** Readings from devices past `calibration_due_on` are flagged on the evidence.

## Decisions (formerly open questions)

- `R-GAP` uses k = 3 by default; the evaluator may pass another threshold per sensor.
- `R-MKT` is indeterminate when gaps cover more than 100 ‰ of the window.
- An episode still open at shipment close runs to the window end, which the evaluator sets to `actual_end`, as long as the last reading is within the gap threshold of it; otherwise it ends at its last reading with a trailing gap.
- A gap longer than the single-excursion limit makes `R-EXC-DUR` indeterminate even if no episode touches it.
- With no readings, `R-THR` is indeterminate (`data_gap`), not within.
