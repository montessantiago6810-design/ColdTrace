package rules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Property-based tests: rapid generates inputs around the limits (short
// windows, sparse and dense readings, repeated sequence numbers, readings
// outside the window) and every evaluation must keep the invariants listed
// in docs/rules/catalog.md. Failing inputs are shrunk to a minimal case.

// genInput draws a valid input. Temperatures cluster around a 2–8 °C range
// so episodes of both directions are common; offsets are whole seconds so
// readings may fall exactly on the window bounds or on each other.
func genInput(t *rapid.T) Input {
	windowMin := rapid.IntRange(1, 600).Draw(t, "windowMin")
	start := t0.Add(time.Duration(rapid.IntRange(0, 86_400).Draw(t, "startSec")) * time.Second)
	end := start.Add(time.Duration(windowMin) * time.Minute)
	minC := int32(rapid.IntRange(-5_000, 5_000).Draw(t, "minC"))
	maxC := minC + int32(rapid.IntRange(0, 10_000).Draw(t, "rangeC"))
	in := Input{
		Limits: Limits{
			MinCMilli:        minC,
			MaxCMilli:        maxC,
			MaxExcursionMin:  int32(rapid.IntRange(0, 240).Draw(t, "maxExcursionMin")),
			MaxCumulativeMin: int32(rapid.IntRange(0, 480).Draw(t, "maxCumulativeMin")),
		},
		Params: Params{
			GapThreshold:        time.Duration(rapid.IntRange(1, 90).Draw(t, "gapThresholdMin")) * time.Minute,
			MaxGapSharePermille: int32(rapid.IntRange(0, 1000).Draw(t, "maxGapSharePermille")),
		},
		WindowStart: start,
		WindowEnd:   end,
	}
	if rapid.Bool().Draw(t, "hasMKT") {
		limit := int32(rapid.IntRange(-10_000, 20_000).Draw(t, "mktLimit"))
		in.Limits.MKTLimitCMilli = &limit
		in.Limits.ActivationEnergyJPerMol = int32(rapid.IntRange(20_000, 300_000).Draw(t, "activationEnergy"))
	}
	windowSec := windowMin * 60
	reading := rapid.Custom(func(t *rapid.T) Reading {
		return Reading{
			Seq:        int64(rapid.IntRange(1, 40).Draw(t, "seq")),
			MeasuredAt: start.Add(time.Duration(rapid.IntRange(-windowSec/10-1, windowSec+windowSec/10).Draw(t, "atSec")) * time.Second),
			TempCMilli: int32(rapid.IntRange(int(minC)-6_000, int(maxC)+6_000).Draw(t, "temp")),
			DoorOpen:   rapid.Bool().Draw(t, "door"),
		}
	})
	in.Readings = rapid.SliceOfN(reading, 0, 60).Draw(t, "readings")
	return in
}

func mustEvaluate(t *rapid.T, in Input) Evaluation {
	ev, err := Evaluate(in)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return ev
}

func jsonOf(t *rapid.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// severity orders outcomes for the monotonicity properties.
func severity(o Outcome) int {
	switch o {
	case Breached:
		return 2
	case Indeterminate:
		return 1
	default:
		return 0
	}
}

func resultFor(t *rapid.T, ev Evaluation, rule Rule) Result {
	for _, r := range ev.Results {
		if r.Rule == rule {
			return r
		}
	}
	t.Fatalf("no %s result", rule)
	return Result{}
}

// Shuffling and redelivering readings changes nothing but the duplicate
// count.
func TestPropertyOrderAndRedeliveryDoNotMatter(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		first := mustEvaluate(t, in)
		replay := in
		replay.Readings = rapid.Permutation(slices.Concat(in.Readings, in.Readings)).Draw(t, "replay")
		second := mustEvaluate(t, replay)
		if want := first.Duplicates + first.Readings + first.Duplicates; second.Duplicates != want {
			t.Fatalf("duplicates %d, want %d", second.Duplicates, want)
		}
		if second.OutsideWindow != 2*first.OutsideWindow {
			t.Fatalf("outside window %d, want %d", second.OutsideWindow, 2*first.OutsideWindow)
		}
		second.Duplicates, second.OutsideWindow = first.Duplicates, first.OutsideWindow
		if a, b := jsonOf(t, first), jsonOf(t, second); !bytes.Equal(a, b) {
			t.Fatalf("replay differs\nfirst:  %s\nsecond: %s", a, b)
		}
	})
}

// Moving the window and every reading by the same amount gives the same
// evaluation relative to the window start.
func TestPropertyTimeShiftDoesNotMatter(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		shift := time.Duration(rapid.Int64Range(-400*24*3600, 400*24*3600).Draw(t, "shiftSec")) * time.Second
		moved := in
		moved.WindowStart, moved.WindowEnd = in.WindowStart.Add(shift), in.WindowEnd.Add(shift)
		moved.Readings = make([]Reading, len(in.Readings))
		for i, r := range in.Readings {
			r.MeasuredAt = r.MeasuredAt.Add(shift)
			moved.Readings[i] = r
		}
		a := jsonOf(t, toView(mustEvaluate(t, in)))
		b := jsonOf(t, toView(mustEvaluate(t, moved)))
		if !bytes.Equal(a, b) {
			t.Fatalf("shift by %s changed the evaluation\nbefore: %s\nafter:  %s", shift, a, b)
		}
	})
}

// Door events are context: they never change an outcome.
func TestPropertyDoorEventsAreContextOnly(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		flipped := in
		flipped.Readings = make([]Reading, len(in.Readings))
		for i, r := range in.Readings {
			r.DoorOpen = !r.DoorOpen
			flipped.Readings[i] = r
		}
		a, b := mustEvaluate(t, in), mustEvaluate(t, flipped)
		if x, y := jsonOf(t, a.Results), jsonOf(t, b.Results); !bytes.Equal(x, y) {
			t.Fatalf("door flags changed results\nbefore: %s\nafter:  %s", x, y)
		}
		if a.Duplicates > 0 {
			// Conflicting copies of one reading may differ only in the
			// door flag; the kept copy is then the closed one either way.
			return
		}
		for i := range a.Episodes {
			if a.Episodes[i].DoorOpenReadings+b.Episodes[i].DoorOpenReadings != a.Episodes[i].Readings {
				t.Fatalf("episode %d door counts %d + %d != %d readings", i,
					a.Episodes[i].DoorOpenReadings, b.Episodes[i].DoorOpenReadings, a.Episodes[i].Readings)
			}
		}
	})
}

// The structural invariants of one evaluation.
func TestPropertyEvaluationInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		ev := mustEvaluate(t, in)
		checkInvariants(t, in, ev)
	})
}

func checkInvariants(t *rapid.T, in Input, ev Evaluation) {
	if ev.EngineVersion != EngineVersion {
		t.Fatalf("engine version %q", ev.EngineVersion)
	}
	if ev.Readings+ev.Duplicates+ev.OutsideWindow != len(in.Readings) {
		t.Fatalf("readings %d + duplicates %d + outside %d != %d inputs",
			ev.Readings, ev.Duplicates, ev.OutsideWindow, len(in.Readings))
	}
	windowMs := ms(in.WindowEnd.Sub(in.WindowStart))
	thrMs := ms(in.Params.GapThreshold)

	// Gaps: in order, disjoint, inside the window, longer than the
	// threshold (a window without readings is one gap, however short).
	var gapTotal int64
	for i, g := range ev.Gaps {
		if g.DurationMs != ms(g.To.Sub(g.From)) || (g.DurationMs <= thrMs && g.Kind != GapWholeWindow) {
			t.Fatalf("gap %d: duration %d ms, span %s, threshold %d ms", i, g.DurationMs, g.To.Sub(g.From), thrMs)
		}
		if g.From.Before(ev.WindowStart) || g.To.After(ev.WindowEnd) {
			t.Fatalf("gap %d outside the window", i)
		}
		if i > 0 && g.From.Before(ev.Gaps[i-1].To) {
			t.Fatalf("gap %d overlaps gap %d", i, i-1)
		}
		want := GapBetween
		switch {
		case ev.Readings == 0:
			want = GapWholeWindow
		case i == 0 && g.From.Equal(ev.WindowStart) && g.AfterSeq == nil:
			want = GapLeading
		case i == len(ev.Gaps)-1 && g.To.Equal(ev.WindowEnd) && g.BeforeSeq == nil:
			want = GapTrailing
		}
		if g.Kind != want {
			t.Fatalf("gap %d kind %s, want %s", i, g.Kind, want)
		}
		gapTotal += g.DurationMs
	}
	if (ev.Readings == 0) != (len(ev.Gaps) == 1 && ev.Gaps[0].Kind == GapWholeWindow) {
		t.Fatalf("no readings must mean exactly one whole-window gap: %d readings, gaps %+v", ev.Readings, ev.Gaps)
	}

	// Episodes: in order, disjoint, inside the window, durations from
	// timestamps, maxPossible = duration + touching gaps.
	outOfRange := 0
	var total, longest int64
	for i, e := range ev.Episodes {
		if e.Start.Before(ev.WindowStart) || e.End.After(ev.WindowEnd) || e.End.Before(e.Start) {
			t.Fatalf("episode %d bounds %s – %s", i, e.Start, e.End)
		}
		if e.DurationMs != ms(e.End.Sub(e.Start)) {
			t.Fatalf("episode %d duration %d ms, span %s", i, e.DurationMs, e.End.Sub(e.Start))
		}
		if i > 0 && e.Start.Before(ev.Episodes[i-1].End) {
			t.Fatalf("episode %d overlaps episode %d", i, i-1)
		}
		if e.Open && (i != len(ev.Episodes)-1 || !e.End.Equal(ev.WindowEnd) || e.GapAfter != nil) {
			t.Fatalf("open episode %d is not the last one ending at the window end", i)
		}
		maxPossible := e.DurationMs
		if g := e.GapBefore; g != nil {
			if *g < 0 || *g >= len(ev.Gaps) || !ev.Gaps[*g].To.Equal(e.Start) {
				t.Fatalf("episode %d gapBefore %d does not end at its start", i, *g)
			}
			maxPossible += ev.Gaps[*g].DurationMs
		}
		if g := e.GapAfter; g != nil {
			if *g < 0 || *g >= len(ev.Gaps) || !ev.Gaps[*g].From.Equal(e.End) {
				t.Fatalf("episode %d gapAfter %d does not start at its end", i, *g)
			}
			maxPossible += ev.Gaps[*g].DurationMs
		}
		if e.MaxPossibleMs != maxPossible {
			t.Fatalf("episode %d maxPossible %d, want %d", i, e.MaxPossibleMs, maxPossible)
		}
		if (e.Direction == High && e.PeakCMilli <= in.Limits.MaxCMilli) ||
			(e.Direction == Low && e.PeakCMilli >= in.Limits.MinCMilli) {
			t.Fatalf("episode %d peak %d is in range", i, e.PeakCMilli)
		}
		if e.Readings < 1 || e.DoorOpenReadings > e.Readings {
			t.Fatalf("episode %d counts readings %d door %d", i, e.Readings, e.DoorOpenReadings)
		}
		outOfRange += e.Readings
		total += e.DurationMs
		longest = max(longest, e.DurationMs)
	}
	if total+gapTotal > windowMs {
		t.Fatalf("episodes %d ms + gaps %d ms exceed the window %d ms", total, gapTotal, windowMs)
	}

	// Results: fixed order, reasons exactly on non-within outcomes, cited
	// indexes valid, evidence consistent with episodes and gaps.
	wantIDs := []string{"R-THR", fmt.Sprintf("R-EXC-DUR-%d", in.Limits.MaxExcursionMin),
		fmt.Sprintf("R-EXC-CUM-%d", in.Limits.MaxCumulativeMin), fmt.Sprintf("R-GAP-%d", in.Params.GapThreshold/time.Minute)}
	if in.Limits.MKTLimitCMilli != nil {
		wantIDs = append(wantIDs, "R-MKT")
	}
	gotIDs := make([]string, len(ev.Results))
	for i, r := range ev.Results {
		gotIDs[i] = r.RuleID
		if (r.Result == WithinLimit) != (r.Reason == "") {
			t.Fatalf("%s: result %s with reason %q", r.RuleID, r.Result, r.Reason)
		}
		for _, e := range r.Episodes {
			if e < 0 || e >= len(ev.Episodes) {
				t.Fatalf("%s cites episode %d of %d", r.RuleID, e, len(ev.Episodes))
			}
		}
		for _, g := range r.Gaps {
			if g < 0 || g >= len(ev.Gaps) {
				t.Fatalf("%s cites gap %d of %d", r.RuleID, g, len(ev.Gaps))
			}
		}
		if r.Result != WithinLimit && len(r.Episodes)+len(r.Gaps) == 0 && r.Rule != RuleMKT {
			t.Fatalf("%s is %s without evidence", r.RuleID, r.Result)
		}
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("rule IDs %v, want %v", gotIDs, wantIDs)
	}

	thr := resultFor(t, ev, RuleThreshold)
	if *thr.OutOfRangeReadings != outOfRange || (thr.Result == Breached) != (outOfRange > 0) {
		t.Fatalf("R-THR %s with %d out-of-range readings, episodes hold %d", thr.Result, *thr.OutOfRangeReadings, outOfRange)
	}
	if dur := resultFor(t, ev, RuleDuration); *dur.ObservedMs != longest || (dur.Result == Breached) != (longest > *dur.LimitMs) {
		t.Fatalf("R-EXC-DUR %s observed %d longest %d limit %d", dur.Result, *dur.ObservedMs, longest, *dur.LimitMs)
	}
	cum := resultFor(t, ev, RuleCumulative)
	if *cum.ObservedMs != total || *cum.GapMs != gapTotal {
		t.Fatalf("R-EXC-CUM observed %d gap %d, want %d and %d", *cum.ObservedMs, *cum.GapMs, total, gapTotal)
	}
	if want := severityOf(total > *cum.LimitMs, total+gapTotal > *cum.LimitMs); cum.Result != want {
		t.Fatalf("R-EXC-CUM %s, want %s", cum.Result, want)
	}
	if gap := resultFor(t, ev, RuleGap); (gap.Result == Breached) != (len(ev.Gaps) > 0) {
		t.Fatalf("R-GAP %s with %d gaps", gap.Result, len(ev.Gaps))
	}

	if in.Limits.MKTLimitCMilli != nil {
		checkMKT(t, in, ev, gapTotal, windowMs, thrMs)
	}
}

func severityOf(breached, indeterminate bool) Outcome {
	switch {
	case breached:
		return Breached
	case indeterminate:
		return Indeterminate
	default:
		return WithinLimit
	}
}

// R-MKT: covered time + gap time fills the window except for a lead-in no
// longer than the threshold, and the value lies between the coldest and
// warmest reading.
func checkMKT(t *rapid.T, in Input, ev Evaluation, gapTotal, windowMs, thrMs int64) {
	r := resultFor(t, ev, RuleMKT)
	m := r.MKT
	if m.GapMs != gapTotal || m.GapSharePermille != int32(gapTotal*1000/windowMs) {
		t.Fatalf("R-MKT gap %d ms share %d‰, want %d ms", m.GapMs, m.GapSharePermille, gapTotal)
	}
	leadIn := windowMs - m.CoveredMs - m.GapMs
	if leadIn < 0 || leadIn > thrMs {
		t.Fatalf("R-MKT covered %d + gaps %d leave a lead-in of %d ms (threshold %d)", m.CoveredMs, m.GapMs, leadIn, thrMs)
	}
	if m.CoveredMs == 0 {
		if r.Result != Indeterminate || r.Reason != ReasonNoCoverage || m.ValueCMilli != nil {
			t.Fatalf("R-MKT without coverage: %s %s", r.Result, r.Reason)
		}
		return
	}
	lo, hi := int32(MaxTempCMilli), int32(MinTempCMilli)
	for _, rd := range in.Readings {
		if !rd.MeasuredAt.Before(in.WindowStart) && rd.MeasuredAt.Before(in.WindowEnd) {
			lo, hi = min(lo, rd.TempCMilli), max(hi, rd.TempCMilli)
		}
	}
	if v := *m.ValueCMilli; v < lo || v > hi {
		t.Fatalf("MKT %d m°C outside the readings' range [%d, %d]", v, lo, hi)
	}
	want := severityOf(*m.ValueCMilli > m.LimitCMilli, false)
	if m.GapSharePermille > m.MaxGapSharePermille {
		want = Indeterminate
	}
	if r.Result != want {
		t.Fatalf("R-MKT %s, want %s", r.Result, want)
	}
}

// Looser limits never make a rule's outcome worse (within < indeterminate
// < breached): longer duration limits, a wider range and a higher MKT
// limit. (A larger gap-share allowance is deliberately not in the list: it
// can turn an indeterminate R-MKT into a breach.)
func TestPropertyLooserLimitsNeverWorsen(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		loose := in
		loose.Limits.MaxExcursionMin += int32(rapid.IntRange(0, 120).Draw(t, "moreExcursion"))
		loose.Limits.MaxCumulativeMin += int32(rapid.IntRange(0, 240).Draw(t, "moreCumulative"))
		loose.Limits.MinCMilli -= int32(rapid.IntRange(0, 3_000).Draw(t, "lowerMin"))
		loose.Limits.MaxCMilli += int32(rapid.IntRange(0, 3_000).Draw(t, "raiseMax"))
		if in.Limits.MKTLimitCMilli != nil {
			v := *in.Limits.MKTLimitCMilli + int32(rapid.IntRange(0, 5_000).Draw(t, "raiseMKT"))
			loose.Limits.MKTLimitCMilli = &v
		}
		strict, relaxed := mustEvaluate(t, in), mustEvaluate(t, loose)
		for i, s := range strict.Results {
			l := relaxed.Results[i]
			if severity(l.Result) > severity(s.Result) {
				t.Fatalf("%s got worse with looser limits: %s → %s (%s)", s.Rule, s.Result, l.Result, l.Reason)
			}
		}
	})
}

// A wider gap threshold never adds gaps: every gap at the wider threshold
// is also a gap at the narrower one.
func TestPropertyWiderGapThresholdKeepsFewerGaps(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		wide := in
		wide.Params.GapThreshold += time.Duration(rapid.IntRange(0, 60).Draw(t, "moreMin")) * time.Minute
		narrow, wider := mustEvaluate(t, in), mustEvaluate(t, wide)
		for _, g := range wider.Gaps {
			if !slices.ContainsFunc(narrow.Gaps, func(h Gap) bool { return h.From.Equal(g.From) && h.To.Equal(g.To) }) {
				t.Fatalf("gap %s – %s appears only at the wider threshold", g.From, g.To)
			}
		}
	})
}
