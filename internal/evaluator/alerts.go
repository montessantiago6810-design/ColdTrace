package evaluator

import (
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// WindowKey is the episode key of rules judged over the whole period
// (cumulative time, MKT): one alert per assignment and rule.
const WindowKey = "window"

// Candidate is something an evaluation says deserves an alert: an episode
// over the duration limit, a gap, or a whole-period rule breached.
type Candidate struct {
	RuleID    string
	Rule      rules.Rule
	Direction rules.Direction // excursion_duration only
	// Key identifies the episode as first seen: direction and start, gap
	// start, or WindowKey.
	Key        string
	Start, End time.Time
	LimitMs    *int64
	ObservedMs *int64
	MKTCMilli  *int32
}

// alertingRules open alerts. R-THR only marks readings.
var alertingRules = map[rules.Rule]bool{
	rules.RuleDuration: true, rules.RuleCumulative: true, rules.RuleGap: true, rules.RuleMKT: true,
}

// Candidates lists the alert candidates of an evaluation, in result order.
// Only breached results count: an indeterminate result is not an alert of
// its own (the gap that causes it is).
func Candidates(ev rules.Evaluation) []Candidate {
	var out []Candidate
	for _, r := range ev.Results {
		if r.Result != rules.Breached || !alertingRules[r.Rule] {
			continue
		}
		switch r.Rule {
		case rules.RuleDuration:
			for _, i := range r.Episodes {
				e := ev.Episodes[i]
				out = append(out, Candidate{
					RuleID: r.RuleID, Rule: r.Rule, Direction: e.Direction,
					Key:   string(e.Direction) + "@" + e.Start.UTC().Format(time.RFC3339Nano),
					Start: e.Start.UTC(), End: e.End.UTC(), LimitMs: r.LimitMs, ObservedMs: ptr(e.DurationMs),
				})
			}
		case rules.RuleGap:
			for _, i := range r.Gaps {
				g := ev.Gaps[i]
				out = append(out, Candidate{
					RuleID: r.RuleID, Rule: r.Rule,
					Key:   "gap@" + g.From.UTC().Format(time.RFC3339Nano),
					Start: g.From.UTC(), End: g.To.UTC(), LimitMs: r.LimitMs, ObservedMs: ptr(g.DurationMs),
				})
			}
		case rules.RuleCumulative:
			out = append(out, Candidate{
				RuleID: r.RuleID, Rule: r.Rule, Key: WindowKey,
				Start: ev.WindowStart, End: ev.WindowEnd, LimitMs: r.LimitMs, ObservedMs: r.ObservedMs,
			})
		case rules.RuleMKT:
			c := Candidate{RuleID: r.RuleID, Rule: r.Rule, Key: WindowKey, Start: ev.WindowStart, End: ev.WindowEnd}
			if r.MKT != nil {
				c.MKTCMilli = r.MKT.ValueCMilli
			}
			out = append(out, c)
		}
	}
	return out
}

func ptr[T any](v T) *T { return &v }

// Alert is the part of a stored alert that matching needs.
type Alert struct {
	ID         string
	RuleID     string
	Direction  rules.Direction
	Key        string
	Start, End time.Time
}

// Match finds the stored alert a candidate belongs to, or returns -1.
//
// The same episode can look different from one evaluation to the next:
// late readings move its start, split it in two or merge it with a
// neighbor, and a gap shrinks when buffered readings arrive. A candidate
// therefore belongs to an alert of the same rule (and direction) whose
// episode shares any instant with it, or, for whole-period rules, to the
// alert with the same key. Matching never opens a second alert for time
// an alert already covers.
func Match(alerts []Alert, c Candidate) int {
	for i, a := range alerts {
		if a.RuleID != c.RuleID || a.Direction != c.Direction {
			continue
		}
		if c.Key == WindowKey || a.Key == WindowKey {
			if a.Key == c.Key {
				return i
			}
			continue
		}
		if a.Key == c.Key || (c.Start.Before(a.End) && a.Start.Before(c.End)) {
			return i
		}
	}
	return -1
}

// Widen returns the union of an alert's episode and a candidate matched to
// it: stored bounds only ever grow.
func Widen(a Alert, c Candidate) (start, end time.Time) {
	start, end = a.Start, a.End
	if c.Start.Before(start) {
		start = c.Start
	}
	if c.End.After(end) {
		end = c.End
	}
	return start, end
}
