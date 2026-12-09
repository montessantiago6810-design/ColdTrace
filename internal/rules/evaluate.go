package rules

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/mkt"
)

// Input bounds, matching the profile limits stored in the database.
const (
	MinTempCMilli  = -100_000
	MaxTempCMilli  = 100_000
	MaxDurationMin = 43_200 // 30 days
	// MaxWindow keeps evaluations bounded: a shipment window may not be
	// longer than a year.
	MaxWindow = 366 * 24 * time.Hour
)

// ErrInvalidInput wraps every validation failure of Evaluate.
var ErrInvalidInput = errors.New("rules: invalid input")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidInput, fmt.Sprintf(format, args...))
}

func validate(in Input) error {
	l, p := in.Limits, in.Params
	switch {
	case !in.WindowEnd.After(in.WindowStart):
		return invalid("window end must be after its start")
	case in.WindowEnd.Sub(in.WindowStart) > MaxWindow:
		return invalid("window longer than %s", MaxWindow)
	case l.MinCMilli < MinTempCMilli || l.MaxCMilli > MaxTempCMilli:
		return invalid("temperature limits out of bounds")
	case l.MinCMilli > l.MaxCMilli:
		return invalid("min %d above max %d", l.MinCMilli, l.MaxCMilli)
	case l.MaxExcursionMin < 0 || l.MaxExcursionMin > MaxDurationMin:
		return invalid("max excursion %d min out of bounds", l.MaxExcursionMin)
	case l.MaxCumulativeMin < 0 || l.MaxCumulativeMin > MaxDurationMin:
		return invalid("max cumulative %d min out of bounds", l.MaxCumulativeMin)
	case p.GapThreshold <= 0 || p.GapThreshold%time.Minute != 0 || p.GapThreshold > MaxDurationMin*time.Minute:
		return invalid("gap threshold must be a positive whole number of minutes up to %d", MaxDurationMin)
	case p.MaxGapSharePermille < 0 || p.MaxGapSharePermille > 1000:
		return invalid("max gap share %d‰ out of [0, 1000]", p.MaxGapSharePermille)
	}
	if l.MKTLimitCMilli != nil {
		if *l.MKTLimitCMilli < MinTempCMilli || *l.MKTLimitCMilli > MaxTempCMilli {
			return invalid("MKT limit out of bounds")
		}
		if l.ActivationEnergyJPerMol < mkt.MinActivationEnergyJMol || l.ActivationEnergyJPerMol > mkt.MaxActivationEnergyJMol {
			return invalid("activation energy %d J/mol out of bounds", l.ActivationEnergyJPerMol)
		}
	}
	for i, r := range in.Readings {
		if r.TempCMilli < MinTempCMilli || r.TempCMilli > MaxTempCMilli {
			return invalid("reading %d temperature out of bounds", i)
		}
	}
	return nil
}

// Evaluate runs every rule over the readings of one sensor in the window.
// The input slice is not modified.
func Evaluate(in Input) (Evaluation, error) {
	if err := validate(in); err != nil {
		return Evaluation{}, err
	}
	ev := Evaluation{
		EngineVersion: EngineVersion,
		WindowStart:   in.WindowStart.UTC(),
		WindowEnd:     in.WindowEnd.UTC(),
		Episodes:      []Episode{},
		Gaps:          []Gap{},
	}

	rs := make([]Reading, 0, len(in.Readings))
	for _, r := range in.Readings {
		if r.MeasuredAt.Before(in.WindowStart) || !r.MeasuredAt.Before(in.WindowEnd) {
			ev.OutsideWindow++
			continue
		}
		r.MeasuredAt = r.MeasuredAt.UTC()
		rs = append(rs, r)
	}
	// A total order, so the first of two conflicting copies is always the
	// same one.
	slices.SortFunc(rs, func(a, b Reading) int {
		return cmp.Or(a.MeasuredAt.Compare(b.MeasuredAt), cmp.Compare(a.Seq, b.Seq),
			cmp.Compare(a.TempCMilli, b.TempCMilli), boolCompare(a.DoorOpen, b.DoorOpen))
	})
	before := len(rs)
	rs = slices.CompactFunc(rs, func(a, b Reading) bool {
		return a.Seq == b.Seq && a.MeasuredAt.Equal(b.MeasuredAt)
	})
	ev.Duplicates = before - len(rs)
	ev.Readings = len(rs)

	t := timeline{in: in, rs: rs}
	t.findGaps(&ev)
	t.findEpisodes(&ev)
	ev.Results = t.results(&ev)
	return ev, nil
}

func boolCompare(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

type timeline struct {
	in Input
	rs []Reading
	// leadingGap is the index of the gap before the first reading, or -1.
	leadingGap int
	// gapAfter[i] is the index of the gap following reading i, or -1.
	gapAfter []int
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

func (t *timeline) findGaps(ev *Evaluation) {
	thr := t.in.Params.GapThreshold
	t.leadingGap = -1
	t.gapAfter = make([]int, len(t.rs))
	if len(t.rs) == 0 {
		ev.Gaps = append(ev.Gaps, Gap{Kind: GapWholeWindow, From: ev.WindowStart, To: ev.WindowEnd,
			DurationMs: ms(ev.WindowEnd.Sub(ev.WindowStart))})
		return
	}
	if d := t.rs[0].MeasuredAt.Sub(t.in.WindowStart); d > thr {
		t.leadingGap = len(ev.Gaps)
		seq := t.rs[0].Seq
		ev.Gaps = append(ev.Gaps, Gap{Kind: GapLeading, From: ev.WindowStart, To: t.rs[0].MeasuredAt,
			DurationMs: ms(d), BeforeSeq: &seq})
	}
	for i := range t.rs {
		t.gapAfter[i] = -1
		from := t.rs[i].MeasuredAt
		after := t.rs[i].Seq
		g := Gap{Kind: GapBetween, From: from, AfterSeq: &after}
		if i+1 < len(t.rs) {
			before := t.rs[i+1].Seq
			g.To, g.BeforeSeq = t.rs[i+1].MeasuredAt, &before
		} else {
			g.Kind, g.To = GapTrailing, ev.WindowEnd
		}
		if d := g.To.Sub(from); d > thr {
			g.DurationMs = ms(d)
			t.gapAfter[i] = len(ev.Gaps)
			ev.Gaps = append(ev.Gaps, g)
		}
	}
}

func (t *timeline) direction(r Reading) Direction {
	switch {
	case r.TempCMilli > t.in.Limits.MaxCMilli:
		return High
	case r.TempCMilli < t.in.Limits.MinCMilli:
		return Low
	default:
		return ""
	}
}

func (t *timeline) findEpisodes(ev *Evaluation) {
	n := len(t.rs)
	for i := 0; i < n; i++ {
		dir := t.direction(t.rs[i])
		if dir == "" {
			continue
		}
		k := i
		for k+1 < n && t.gapAfter[k] < 0 && t.direction(t.rs[k+1]) == dir {
			k++
		}
		e := Episode{Direction: dir, Start: t.rs[i].MeasuredAt, FirstSeq: t.rs[i].Seq, LastSeq: t.rs[k].Seq,
			Readings: k - i + 1, PeakCMilli: t.rs[i].TempCMilli}
		for _, r := range t.rs[i : k+1] {
			if (dir == High && r.TempCMilli > e.PeakCMilli) || (dir == Low && r.TempCMilli < e.PeakCMilli) {
				e.PeakCMilli = r.TempCMilli
			}
			if r.DoorOpen {
				e.DoorOpenReadings++
			}
		}
		gb := t.leadingGap
		if i > 0 {
			gb = t.gapAfter[i-1]
		}
		switch {
		case t.gapAfter[k] >= 0:
			e.End = t.rs[k].MeasuredAt
			ga := t.gapAfter[k]
			e.GapAfter = &ga
		case k+1 < n:
			e.End = t.rs[k+1].MeasuredAt
		default:
			e.End, e.Open = ev.WindowEnd, true
		}
		e.DurationMs = ms(e.End.Sub(e.Start))
		e.MaxPossibleMs = e.DurationMs
		if gb >= 0 {
			e.GapBefore = &gb
			e.MaxPossibleMs += ev.Gaps[gb].DurationMs
		}
		if e.GapAfter != nil {
			e.MaxPossibleMs += ev.Gaps[*e.GapAfter].DurationMs
		}
		ev.Episodes = append(ev.Episodes, e)
		i = k
	}
}

// coverage returns the MKT samples: each reading holds its temperature
// until the next reading (or the window end) unless a gap follows it.
func (t *timeline) coverage(ev *Evaluation) []mkt.Sample {
	samples := make([]mkt.Sample, 0, len(t.rs))
	for i, r := range t.rs {
		if t.gapAfter[i] >= 0 {
			continue
		}
		next := ev.WindowEnd
		if i+1 < len(t.rs) {
			next = t.rs[i+1].MeasuredAt
		}
		samples = append(samples, mkt.Sample{TempCMilli: r.TempCMilli, Weight: next.Sub(r.MeasuredAt)})
	}
	return samples
}

func ptr[T any](v T) *T { return &v }

func indexes(n int, keep func(int) bool) []int {
	var out []int
	for i := range n {
		if keep(i) {
			out = append(out, i)
		}
	}
	return out
}

func all(int) bool { return true }

func (t *timeline) results(ev *Evaluation) []Result {
	l := t.in.Limits
	var gapTotal, longestGap int64
	for _, g := range ev.Gaps {
		gapTotal += g.DurationMs
		longestGap = max(longestGap, g.DurationMs)
	}
	var total, longest int64
	for _, e := range ev.Episodes {
		total += e.DurationMs
		longest = max(longest, e.DurationMs)
	}
	outOfRange := 0
	for _, e := range ev.Episodes {
		outOfRange += e.Readings
	}

	out := make([]Result, 0, 5)

	// R-THR
	thr := Result{RuleID: "R-THR", Rule: RuleThreshold, Result: WithinLimit, OutOfRangeReadings: ptr(outOfRange)}
	switch {
	case outOfRange > 0:
		thr.Result, thr.Reason = Breached, ReasonOutOfRange
		thr.Episodes = indexes(len(ev.Episodes), all)
	case len(ev.Gaps) > 0:
		thr.Result, thr.Reason = Indeterminate, ReasonDataGap
		thr.Gaps = indexes(len(ev.Gaps), all)
	}
	out = append(out, thr)

	// R-EXC-DUR-n
	durLimit := ms(time.Duration(l.MaxExcursionMin) * time.Minute)
	dur := Result{RuleID: fmt.Sprintf("R-EXC-DUR-%d", l.MaxExcursionMin), Rule: RuleDuration, Result: WithinLimit,
		LimitMs: ptr(durLimit), ObservedMs: ptr(longest)}
	if over := indexes(len(ev.Episodes), func(i int) bool { return ev.Episodes[i].DurationMs > durLimit }); over != nil {
		dur.Result, dur.Reason, dur.Episodes = Breached, ReasonEpisodeOverLimit, over
	} else {
		uncertain := indexes(len(ev.Episodes), func(i int) bool { return ev.Episodes[i].MaxPossibleMs > durLimit })
		cited := make([]bool, len(ev.Gaps))
		for _, i := range uncertain {
			if g := ev.Episodes[i].GapBefore; g != nil {
				cited[*g] = true
			}
			if g := ev.Episodes[i].GapAfter; g != nil {
				cited[*g] = true
			}
		}
		for i, g := range ev.Gaps {
			if g.DurationMs > durLimit {
				cited[i] = true
			}
		}
		gaps := indexes(len(ev.Gaps), func(i int) bool { return cited[i] })
		switch {
		case uncertain != nil:
			dur.Result, dur.Reason, dur.Episodes, dur.Gaps = Indeterminate, ReasonGapAtBoundary, uncertain, gaps
		case gaps != nil:
			dur.Result, dur.Reason, dur.Gaps = Indeterminate, ReasonGapLongerThanLimit, gaps
		}
	}
	out = append(out, dur)

	// R-EXC-CUM-n
	cumLimit := ms(time.Duration(l.MaxCumulativeMin) * time.Minute)
	cum := Result{RuleID: fmt.Sprintf("R-EXC-CUM-%d", l.MaxCumulativeMin), Rule: RuleCumulative, Result: WithinLimit,
		LimitMs: ptr(cumLimit), ObservedMs: ptr(total), GapMs: ptr(gapTotal)}
	switch {
	case total > cumLimit:
		cum.Result, cum.Reason = Breached, ReasonTotalOverLimit
		cum.Episodes = indexes(len(ev.Episodes), all)
	case total+gapTotal > cumLimit:
		cum.Result, cum.Reason = Indeterminate, ReasonGapsCouldExceed
		cum.Episodes = indexes(len(ev.Episodes), all)
		cum.Gaps = indexes(len(ev.Gaps), all)
	}
	out = append(out, cum)

	// R-GAP-n
	gapLimit := ms(t.in.Params.GapThreshold)
	gap := Result{RuleID: fmt.Sprintf("R-GAP-%d", int64(t.in.Params.GapThreshold/time.Minute)), Rule: RuleGap,
		Result: WithinLimit, LimitMs: ptr(gapLimit), ObservedMs: ptr(longestGap)}
	if len(ev.Gaps) > 0 {
		gap.Result, gap.Reason = Breached, ReasonGapOverThreshold
		gap.Gaps = indexes(len(ev.Gaps), all)
	}
	out = append(out, gap)

	// R-MKT
	if l.MKTLimitCMilli != nil {
		out = append(out, t.mktResult(ev, gapTotal))
	}
	return out
}

func (t *timeline) mktResult(ev *Evaluation, gapTotal int64) Result {
	l, p := t.in.Limits, t.in.Params
	window := ms(ev.WindowEnd.Sub(ev.WindowStart))
	e := &MKTEvidence{
		LimitCMilli:             *l.MKTLimitCMilli,
		ActivationEnergyJPerMol: l.ActivationEnergyJPerMol,
		GapMs:                   gapTotal,
		// gapTotal ≤ window ≤ MaxWindow, so the product fits in int64.
		GapSharePermille:    int32(gapTotal * 1000 / window), //nolint:gosec // bounded to [0, 1000]
		MaxGapSharePermille: p.MaxGapSharePermille,
	}
	res := Result{RuleID: "R-MKT", Rule: RuleMKT, Result: WithinLimit, MKT: e}
	samples := t.coverage(ev)
	for _, s := range samples {
		e.CoveredMs += ms(s.Weight)
	}
	value, err := mkt.Celsius(samples, l.ActivationEnergyJPerMol)
	if err != nil {
		// Inputs are validated, so the only possible error is no coverage.
		res.Result, res.Reason = Indeterminate, ReasonNoCoverage
		return res
	}
	e.ValueCMilli = ptr(mkt.RoundMilli(value))
	switch {
	case e.GapSharePermille > p.MaxGapSharePermille:
		res.Result, res.Reason = Indeterminate, ReasonGapShareOverLimit
	case *e.ValueCMilli > *l.MKTLimitCMilli:
		res.Result, res.Reason = Breached, ReasonMKTOverLimit
	}
	return res
}
