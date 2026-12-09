// Package evaluator runs the rule engine continuously over the readings of
// moving shipments. This file and alerts.go hold the pure parts: where an
// evaluation window ends (the watermark), when an evaluation is worth
// recording, and which alert an engine result belongs to. The database work
// lives in internal/store (EvaluationStore) and the loop in worker.go.
//
// Lateness policy (docs/evaluator.md):
//   - The watermark of an assignment trails its newest reading by the
//     allowed lateness: readings measured before it are expected to have
//     arrived. A sensor that stays silent longer than the idle timeout no
//     longer holds the watermark back, so its silence shows up as a gap.
//   - The watermark never moves backwards and never passes the server
//     clock (device clocks can run ahead).
//   - Readings that arrive behind the watermark (late) are still used: the
//     whole period is evaluated again until the shipment is closed.
//   - After the close one final evaluation is made with the readings
//     received up to the close; anything received later is post-close data
//     and only counted.
package evaluator

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// Policy holds the evaluator settings.
type Policy struct {
	// Interval is the pause between two passes over the due assignments.
	Interval time.Duration
	// AllowedLateness is how far the watermark trails the newest reading.
	AllowedLateness time.Duration
	// IdleTimeout: a sensor silent for longer no longer holds the
	// watermark back. Must be at least AllowedLateness.
	IdleTimeout time.Duration
	// ExpectedInterval is how often sensors report; the gap threshold is
	// rules.DefaultGapFactor times this. Whole minutes.
	ExpectedInterval time.Duration
	// Batch is the most assignments handled per pass.
	Batch int
}

// DefaultPolicy matches the simulator's one-minute sensors.
func DefaultPolicy() Policy {
	return Policy{
		Interval:         5 * time.Second,
		AllowedLateness:  5 * time.Minute,
		IdleTimeout:      15 * time.Minute,
		ExpectedInterval: time.Minute,
		Batch:            200,
	}
}

// Validate reports settings the evaluator cannot work with.
func (p Policy) Validate() error {
	var errs []error
	if p.Interval < 100*time.Millisecond || p.Interval > 10*time.Minute {
		errs = append(errs, errors.New("interval must be between 100ms and 10m"))
	}
	if p.AllowedLateness < 0 || p.AllowedLateness > 24*time.Hour {
		errs = append(errs, errors.New("allowed lateness must be between 0 and 24h"))
	}
	if p.IdleTimeout < p.AllowedLateness || p.IdleTimeout > 7*24*time.Hour {
		errs = append(errs, errors.New("idle timeout must be at least the allowed lateness and at most 7 days"))
	}
	if p.ExpectedInterval < time.Minute || p.ExpectedInterval%time.Minute != 0 ||
		p.ExpectedInterval*rules.DefaultGapFactor > rules.MaxDurationMin*time.Minute {
		errs = append(errs, errors.New("expected interval must be a whole number of minutes (at least 1)"))
	}
	if p.Batch < 1 || p.Batch > 10_000 {
		errs = append(errs, errors.New("batch must be between 1 and 10000"))
	}
	return errors.Join(errs...)
}

// Params returns the rule engine parameters for this policy.
func (p Policy) Params() rules.Params {
	return rules.DefaultParams(p.ExpectedInterval)
}

// Watermark is the instant before which an assignment's readings are taken
// as complete. newest is the latest measured_at in the period (nil without
// readings), previous the stored watermark (nil the first time). The result
// is truncated to the whole minute: passes within the same minute see the
// same window, so an idle assignment is evaluated at most once a minute.
func (p Policy) Watermark(now time.Time, newest, previous *time.Time) time.Time {
	wm := now.Add(-p.IdleTimeout)
	if newest != nil {
		n := *newest
		if n.After(now) {
			n = now
		}
		if e := n.Add(-p.AllowedLateness); e.After(wm) {
			wm = e
		}
	}
	wm = wm.UTC().Truncate(time.Minute)
	if previous != nil && previous.After(wm) {
		wm = previous.UTC()
	}
	return wm
}

// Period is a device assignment period, [From, To); To nil while open.
type Period struct {
	From time.Time
	To   *time.Time
}

// Window returns the evaluation window of a period: from its start to the
// watermark (or the end of the period, whichever comes first), capped at
// rules.MaxWindow. ok is false while the window is empty.
func Window(period Period, watermark time.Time) (start, end time.Time, ok bool) {
	start, end = period.From.UTC(), watermark.UTC()
	if period.To != nil && period.To.Before(end) {
		end = period.To.UTC()
	}
	if limit := start.Add(rules.MaxWindow); end.After(limit) {
		end = limit
	}
	return start, end, end.After(start)
}

// FinalWindow is the window of the evaluation made after the close: the
// whole period. closedAt bounds an open period (which delivery normally
// closes).
func FinalWindow(period Period, closedAt time.Time) (start, end time.Time, ok bool) {
	to := closedAt
	if period.To != nil {
		to = *period.To
	}
	return Window(Period{From: period.From, To: &to}, to)
}

// Reading is a reading as the evaluator sees it: the engine's view plus
// when it reached the server.
type Reading struct {
	rules.Reading
	ReceivedAt time.Time
}

// InputDigest is the SHA-256 of everything an evaluation depends on. Two
// passes with the same digest give the same evaluation, so the second is
// skipped. Readings must be in the order the store returns them
// (measured_at, seq).
func InputDigest(profileID string, profileVersion int32, limits rules.Limits, params rules.Params,
	start, end time.Time, readings []Reading,
) [32]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d|%+v|%+v|", rules.EngineVersion, profileID, profileVersion, limitsKey(limits), params)
	fmt.Fprintf(h, "%d|%d|%d|", start.UnixNano(), end.UnixNano(), len(readings))
	var buf [8 + 8 + 4 + 1]byte
	for _, r := range readings {
		binary.BigEndian.PutUint64(buf[0:], uint64(r.Seq))                   //nolint:gosec // bit pattern only
		binary.BigEndian.PutUint64(buf[8:], uint64(r.MeasuredAt.UnixNano())) //nolint:gosec // bit pattern only
		binary.BigEndian.PutUint32(buf[16:], uint32(r.TempCMilli))           //nolint:gosec // bit pattern only
		buf[20] = 0
		if r.DoorOpen {
			buf[20] = 1
		}
		_, _ = h.Write(buf[:])
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func limitsKey(l rules.Limits) string {
	mktLimit := "none"
	if l.MKTLimitCMilli != nil {
		mktLimit = fmt.Sprint(*l.MKTLimitCMilli)
	}
	return fmt.Sprintf("%d,%d,%d,%d,%s,%d", l.MinCMilli, l.MaxCMilli, l.MaxExcursionMin, l.MaxCumulativeMin,
		mktLimit, l.ActivationEnergyJPerMol)
}

// OutcomeDigest is the SHA-256 of what an evaluation concluded, leaving out
// what changes on every pass without changing a conclusion (window end,
// the growing length of an open episode or a trailing gap, the MKT value).
// A new evaluation is recorded only when it differs from the last one.
func OutcomeDigest(ev rules.Evaluation) [32]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|", ev.EngineVersion, ev.WindowStart.UnixNano())
	for _, e := range ev.Episodes {
		fmt.Fprintf(h, "e:%s:%d:%d:%t|", e.Direction, e.Start.UnixNano(), e.FirstSeq, e.Open)
	}
	for _, g := range ev.Gaps {
		fmt.Fprintf(h, "g:%s:%d|", g.Kind, g.From.UnixNano())
	}
	for _, r := range ev.Results {
		fmt.Fprintf(h, "r:%s:%s:%s:%v:%v|", r.RuleID, r.Result, r.Reason, r.Episodes, r.Gaps)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// Trigger says why an evaluation was recorded.
type Trigger string

// Triggers.
const (
	TriggerWatermark Trigger = "watermark"
	TriggerLateData  Trigger = "late_data"
	TriggerFinal     Trigger = "final"
)

// LateReadings counts the readings that arrived after the previous
// evaluation although they were measured inside its window: the readings
// that made this one necessary. Zero on the first evaluation.
func LateReadings(readings []Reading, evaluatedThrough, receivedThrough *time.Time) int {
	if evaluatedThrough == nil || receivedThrough == nil {
		return 0
	}
	n := 0
	for _, r := range readings {
		if r.ReceivedAt.After(*receivedThrough) && r.MeasuredAt.Before(*evaluatedThrough) {
			n++
		}
	}
	return n
}
