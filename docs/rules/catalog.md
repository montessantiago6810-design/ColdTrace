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

## Formulas

Notation for one evaluation: window `[S, E)`, distinct readings `r₁ … rₙ` sorted by `(tᵢ, seqᵢ)`, gap threshold `θ`, temperatures `xᵢ` in m°C.

| Quantity | Definition |
|---|---|
| Gap between `rᵢ` and `rᵢ₊₁` | `tᵢ₊₁ − tᵢ > θ` |
| Leading gap | `t₁ − S > θ` |
| Trailing gap | `E − tₙ > θ` |
| Whole-window gap | `n = 0` (always, even when `E − S ≤ θ`) |
| `G` (gap time) | sum of all gap durations |
| Covered time of `rᵢ` | `tᵢ₊₁ − tᵢ` (or `E − tₙ` for the last reading) when no gap follows `rᵢ`, else 0 |
| Lead-in | `t₁ − S` when that is `≤ θ`: neither covered nor gap |
| Episode duration `d` | `end − start` from timestamps (see Episodes) |
| `maxPossible` | `d` + length of `gapBefore` + length of `gapAfter` |
| `D` (known total out of range) | sum of episode durations |
| Gap share | `⌊G · 1000 / (E − S)⌋` ‰ |

So `covered + G + lead-in = E − S` for every evaluation, and `D + G ≤ E − S`.

Rule outcomes, with `n` the limit in milliseconds:

```text
R-EXC-DUR  breached       ⇔ ∃ episode: d > n
           indeterminate  ⇔ not breached ∧ (∃ episode with a boundary gap: maxPossible > n  ∨  ∃ gap > n)
R-EXC-CUM  breached       ⇔ D > n
           indeterminate  ⇔ D ≤ n < D + G
R-MKT      indeterminate  ⇔ covered = 0  ∨  gap share > allowed share
           breached       ⇔ not indeterminate ∧ round(MKT) > limit
```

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

## Worked examples

All three are golden fixtures in `internal/rules/testdata/golden/`: limits 2–8 °C, single excursion 30 min, cumulative 60 min, MKT limit 8 °C, ΔH 83,144 J/mol, readings every 5 min, so `θ` = 15 min. Times are minutes from the window start.

### A breach with the door open (`04-excursion-over-limit-door-open.json`)

Window 0–120. Readings at 5 °C until 15, 9.5 °C (door open) at 20 and 25, 9 °C from 30 to 50, 5 °C from 55.

- One high episode: starts at 20 (first high reading), ends at 55 (first reading back in range): `d` = 35 min, 7 readings, peak 9.5 °C, 2 with the door open. No gap touches it, so `maxPossible` = 35.
- `R-EXC-DUR-30`: 35 > 30 → **breached** (`episode_over_limit`). The open door is reported, not excused.
- `R-EXC-CUM-60`: `D` = 35, `G` = 0 → within.
- `R-MKT`: covered 120 min (85 at 5 °C, 10 at 9.5 °C, 25 at 9 °C) → 6.436 °C ≤ 8 → within.

### An episode that starts in a gap (`06-gap-at-episode-start.json`)

Window 0–120. 5 °C from 0 to 30, nothing until 50, 9 °C from 50 to 70, 5 °C from 75.

- Gap 30–50 (20 min > 15). The episode starts at 50 and ends at 75: `d` = 25, `gapBefore` = the gap, `maxPossible` = 25 + 20 = 45.
- `R-EXC-DUR-30`: 25 ≤ 30, but 45 > 30 with a boundary gap → **indeterminate** (`gap_at_episode_boundary`). The excursion may have started as early as minute 30.
- `R-EXC-CUM-60`: `D + G` = 45 ≤ 60 → within.
- `R-GAP-15`: breached, longest gap 20 min.
- `R-MKT`: covered 100 min (75 at 5 °C, 25 at 9 °C; the reading at 30 covers nothing because a gap follows it) → 6.195 °C, but gap share ⌊20 · 1000 / 120⌋ = 166 ‰ > 100 ‰ → **indeterminate** (`gap_share_over_limit`).

### Cumulative time hidden in a gap (`10-cumulative-indeterminate-through-gap.json`)

Window 0–180. Two 20-min high episodes (20–40 and 130–150) and a 25-min gap (80–105) in an in-range stretch.

- `R-EXC-DUR-30`: longest episode 20, no boundary gap, the gap (25) is not longer than 30 → within.
- `R-EXC-CUM-60`: `D` = 40 ≤ 60 but `D + G` = 65 > 60 → **indeterminate** (`gaps_could_exceed_limit`).
- `R-MKT`: gap share ⌊25 · 1000 / 180⌋ = 138 ‰ → indeterminate.

## Invariants

Property-based tests (`internal/rules/property_test.go`, `internal/mkt/property_test.go`, using `pgregory.net/rapid`) check these on thousands of generated inputs — short and long windows, readings on the bounds, repeated sequence numbers, readings outside the window — and shrink any failure to a minimal case:

1. **Replay.** Shuffling the readings and delivering each twice changes only the duplicate count.
2. **Time shift.** Moving the window and all readings by the same amount gives the same evaluation relative to the window start.
3. **Door flags** never change a result.
4. **Accounting.** `readings + duplicates + outsideWindow` = input size; `covered + G + lead-in` = window with `0 ≤ lead-in ≤ θ`; `D + G ≤` window.
5. **Gaps** are ordered, disjoint, inside the window and longer than `θ` (except the whole-window gap); their kind matches their position.
6. **Episodes** are ordered and disjoint, inside the window, `d` = `end − start`, `maxPossible` = `d` + the gaps that touch them, at most one is open and it is the last; peaks are out of range in the episode's direction.
7. **Results** come in the fixed order with the IDs above, carry a reason exactly when not within, cite only existing episodes and gaps, and agree with the formulas.
8. **Looser limits never worsen an outcome** (within < indeterminate < breached): longer duration limits, a wider range or a higher MKT limit. A larger gap-share allowance is not on this list on purpose — it can turn an indeterminate `R-MKT` into a breach.
9. **A wider gap threshold** never adds a gap.
10. **MKT** lies between the coldest and warmest covering reading, is never below the time-weighted arithmetic mean, equals the temperature of a constant series, depends only on time shares, and never drops when a reading gets warmer. Weights summing past the int64 nanosecond range are refused.

## Versioning

`rules.EngineVersion` (currently `rules-1.0.0`) names the semantics in this catalog, and every `Evaluation` carries it; stored evaluations keep the version they were computed with, so a later engine never silently reinterprets an old result. The evaluator stores it in `rule_evaluations.engine_version` and on every alert, next to the pinned profile version and the gap threshold ([evaluator.md](../evaluator.md)).

- **Patch** (`1.0.x`): bug fixes that make the engine match this catalog. Existing golden fixtures keep passing.
- **Minor** (`1.x.0`): new rules or new evidence fields; existing outcomes do not change.
- **Major** (`x.0.0`): any change to an existing rule's outcome for some input (thresholds, rounding, gap handling). Requires updating this catalog and the golden fixtures by hand.

`internal/rules/catalog_test.go` keeps this file's version and rule IDs in step with the code.
