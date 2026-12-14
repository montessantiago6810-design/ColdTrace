//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/evaluator"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// evalReading is a reading measured `min` minutes after t0 and received
// at `recv` minutes.
func evalReading(d devices.Device, seq int64, min float64, temp int32, recv float64) ingest.Reading {
	return ingest.Reading{
		OrgID: d.OrgID, DeviceID: d.ID, Seq: seq,
		MeasuredAt: t0.Add(time.Duration(min * float64(time.Minute))),
		ReceivedAt: t0.Add(time.Duration(recv * float64(time.Minute))),
		TempCMilli: temp, Source: ingest.SourceMQTT,
	}
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

type evalFixture struct {
	readingFixture
	svc      *shipments.Service
	clock    *time.Time
	ship     shipments.Detail
	assign   shipments.Assignment
	es       *store.EvaluationStore
	policy   evaluator.Policy
	dana     uuid.UUID
	readings *store.ReadingStore
}

func evalSetup(t *testing.T) *evalFixture {
	t.Helper()
	f := &evalFixture{readingFixture: readingSetup(t), policy: evaluator.DefaultPolicy()}
	ctx := context.Background()
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	dana, _ := q.GetUserByEmail(ctx, "dana@nordic-pharma.example")
	f.dana = dana.ID
	clock := t0.Add(-time.Hour)
	f.clock = &clock
	f.svc = shipments.NewService(store.NewShipmentStore(f.pool), func() time.Time { return *f.clock })
	f.es = store.NewEvaluationStore(f.pool)
	f.readings = store.NewReadingStore(f.pool)

	p, err := f.svc.CreateProfile(ctx, f.nordic.ID, quinn.ID, shipments.NewProfile{Code: "VAX", Name: "Vaccines", Limits: limits(10)})
	if err != nil {
		t.Fatal(err)
	}
	ship, err := f.svc.CreateShipment(ctx, f.nordic.ID, dana.ID, shipments.NewShipment{Reference: "EV-1", ProfileID: p.Profile.ID.String(), Legs: route()})
	if err != nil {
		t.Fatal(err)
	}
	f.assign, err = f.svc.Assign(ctx, f.nordic.ID, ship.Shipment.ID, dana.ID, shipments.NewAssignment{
		DeviceID: f.sensor.ID.String(), From: t0.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.ship = f.transition(t, 0, shipments.ActionStart, ship)
	return f
}

func (f *evalFixture) transition(t *testing.T, min float64, a shipments.Action, cur shipments.Detail) shipments.Detail {
	t.Helper()
	*f.clock = t0.Add(time.Duration(min * float64(time.Minute)))
	d, err := f.svc.Transition(context.Background(), f.nordic.ID, cur.Shipment.ID, f.dana, a, shipments.TransitionInput{Version: cur.Shipment.Version})
	if err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	return d
}

func (f *evalFixture) write(t *testing.T, rs ...ingest.Reading) {
	t.Helper()
	if _, err := f.readings.WriteBatch(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
}

func (f *evalFixture) step(t *testing.T, nowMin float64) evaluator.StepResult {
	t.Helper()
	res, err := f.es.Step(context.Background(), f.assign.ID, t0.Add(time.Duration(nowMin*float64(time.Minute))), f.policy)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

type alertRow struct {
	RuleID, Key string
	Start, End  time.Time
	First, Last int64
}

func (f *evalFixture) alerts(t *testing.T) []alertRow {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `SELECT rule_id, episode_key, episode_start, episode_end, first_evaluation_id, last_evaluation_id
		FROM alerts WHERE assignment_id = $1 ORDER BY opened_at, rule_id`, f.assign.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []alertRow
	for rows.Next() {
		var a alertRow
		if err := rows.Scan(&a.RuleID, &a.Key, &a.Start, &a.End, &a.First, &a.Last); err != nil {
			t.Fatal(err)
		}
		a.Start, a.End = a.Start.UTC(), a.End.UTC()
		out = append(out, a)
	}
	return out
}

// noChange reports a step that did nothing (the watermark it reports is
// only a position).
func noChange(r evaluator.StepResult) bool {
	r.Watermark = nil
	return r == evaluator.StepResult{}
}

func minute(m float64) time.Time { return t0.Add(time.Duration(m * float64(time.Minute))) }

// TestEvaluatorLifecycle walks one sensor through a shipment: an excursion
// opens one alert; repeats and restarts change nothing; late readings move
// the episode without a second alert; a silent sensor opens a gap alert
// that buffered readings later fill; the close makes one final evaluation;
// readings received after the close are flagged once.
func TestEvaluatorLifecycle(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	s := f.sensor

	// Minutes 0–39 in range, 40–59 at 9.5 °C (limit 8 °C, 10 min allowed).
	var batch []ingest.Reading
	for m := int64(0); m < 60; m++ {
		temp := int32(5000)
		if m >= 40 {
			temp = 9500
		}
		batch = append(batch, evalReading(s, m, float64(m), temp, float64(m)+0.05))
	}
	f.write(t, batch...)

	// now 65: watermark = 59 − 5 = 54 (whole minutes), episode 40→54 open.
	res := f.step(t, 65)
	if !res.Evaluated || res.Trigger != evaluator.TriggerWatermark || res.AlertsOpened != 1 {
		t.Fatalf("first step %+v", res)
	}
	as := f.alerts(t)
	if len(as) != 1 || as[0].RuleID != "R-EXC-DUR-10" || as[0].Key != "high@"+minute(40).Format(time.RFC3339Nano) ||
		!as[0].End.Equal(minute(54)) {
		t.Fatalf("alerts %+v", as)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE type = 'alert.opened'`); n != 1 {
		t.Fatalf("outbox %d", n)
	}
	var wm time.Time
	if err := f.pool.QueryRow(ctx, `SELECT watermark FROM evaluation_states WHERE assignment_id = $1`, f.assign.ID).Scan(&wm); err != nil || !wm.Equal(minute(54)) {
		t.Fatalf("watermark %s %v", wm, err)
	}

	// Same clock again, and a restarted evaluator: nothing changes.
	if res := f.step(t, 65.5); !noChange(res) {
		t.Fatalf("repeat %+v", res)
	}
	if res, err := store.NewEvaluationStore(f.pool).Step(ctx, f.assign.ID, minute(65.5), f.policy); err != nil || !noChange(res) {
		t.Fatalf("restart %+v %v", res, err)
	}

	// Five more minutes of excursion, evaluated by four racing evaluators:
	// the open episode grows, the outcome stays, no new alert.
	var more []ingest.Reading
	for m := int64(60); m < 65; m++ {
		more = append(more, evalReading(s, m, float64(m), 9500, float64(m)+0.05))
	}
	f.write(t, more...)
	before := count(t, f.pool, `SELECT count(*) FROM rule_evaluations`)
	var wg sync.WaitGroup
	results := make([]evaluator.StepResult, 4)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := store.NewEvaluationStore(f.pool).Step(ctx, f.assign.ID, minute(70), f.policy)
			if err != nil {
				t.Error(err)
			}
			results[i] = r
		}()
	}
	wg.Wait()
	if n := count(t, f.pool, `SELECT count(*) FROM rule_evaluations`); n != before {
		t.Fatalf("growing episode recorded %d evaluations", n-before)
	}
	updates := 0
	for _, r := range results {
		updates += r.AlertsUpdated
		if r.AlertsOpened != 0 {
			t.Fatalf("racing step opened an alert: %+v", r)
		}
	}
	if as := f.alerts(t); updates != 1 || len(as) != 1 || !as[0].End.Equal(minute(59)) {
		t.Fatalf("updates %d, alerts %+v", updates, as)
	}

	// A buffered reading from 39.5 min (9.6 °C) arrives late: the episode
	// now starts earlier. Same alert, widened; evaluation marked late_data.
	f.write(t, evalReading(s, 1000, 39.5, 9600, 71))
	res = f.step(t, 71.5)
	if !res.Evaluated || res.Trigger != evaluator.TriggerLateData || res.LateReadings != 1 || res.AlertsOpened != 0 || res.AlertsUpdated != 1 {
		t.Fatalf("late step %+v", res)
	}
	if as := f.alerts(t); len(as) != 1 || !as[0].Start.Equal(minute(39.5)) || as[0].Last <= as[0].First {
		t.Fatalf("after late data %+v", as)
	}

	// The sensor goes silent after 64 min. At 100 min the idle advance
	// moves the watermark to 85: a trailing gap 64→85 opens a gap alert.
	res = f.step(t, 100)
	if !res.Evaluated || res.AlertsOpened != 1 {
		t.Fatalf("silent step %+v", res)
	}
	// Its buffer arrives (65–90 in range): the gap disappears, nothing new opens.
	var buffered []ingest.Reading
	for m := int64(65); m <= 90; m++ {
		buffered = append(buffered, evalReading(s, m, float64(m), 5000, 100.5))
	}
	f.write(t, buffered...)
	res = f.step(t, 101)
	if !res.Evaluated || res.Trigger != evaluator.TriggerLateData || res.LateReadings != 20 || res.AlertsOpened != 0 {
		t.Fatalf("buffer step %+v", res)
	}
	var current json.RawMessage
	if err := f.pool.QueryRow(ctx, `SELECT current_evaluation FROM evaluation_states WHERE assignment_id = $1`, f.assign.ID).Scan(&current); err != nil {
		t.Fatal(err)
	}
	var cur struct {
		Gaps     []any `json:"gaps"`
		Episodes []struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"episodes"`
	}
	if err := json.Unmarshal(current, &cur); err != nil || len(cur.Gaps) != 0 || len(cur.Episodes) != 1 ||
		!cur.Episodes[0].End.Equal(minute(65)) {
		t.Fatalf("current evaluation %s", current)
	}

	// Deliver at 91 (the period ends), close at 120: one final evaluation
	// over [0, 91) with what was received by the close.
	f.ship = f.transition(t, 91, shipments.ActionDeliver, f.ship)
	f.ship = f.transition(t, 120, shipments.ActionClose, f.ship)
	res = f.step(t, 121)
	if !res.Evaluated || res.Trigger != evaluator.TriggerFinal || !res.Finalized || res.AlertsOpened != 0 {
		t.Fatalf("final step %+v", res)
	}
	var final struct {
		End     time.Time
		Trigger string
	}
	if err := f.pool.QueryRow(ctx, `SELECT window_end, trigger FROM rule_evaluations WHERE assignment_id = $1 ORDER BY id DESC LIMIT 1`,
		f.assign.ID).Scan(&final.End, &final.Trigger); err != nil || !final.End.Equal(minute(91)) || final.Trigger != "final" {
		t.Fatalf("final evaluation %+v %v", final, err)
	}
	if res := f.step(t, 122); !noChange(res) {
		t.Fatalf("after final %+v", res)
	}

	// A gateway backfills a reading of the period after the close: flagged
	// once for QA, never evaluated.
	evals := count(t, f.pool, `SELECT count(*) FROM rule_evaluations`)
	f.write(t, evalReading(s, 2000, 90.5, 12000, 130))
	if res := f.step(t, 131); res.PostCloseReadings != 1 || res.Evaluated {
		t.Fatalf("post-close %+v", res)
	}
	f.write(t, evalReading(s, 2001, 90.7, 12000, 132))
	if res := f.step(t, 133); res.PostCloseReadings != 1 {
		t.Fatalf("post-close again %+v", res)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE type = 'shipment.post_close_data' AND aggregate_id = $1`, f.ship.Shipment.ID); n != 1 {
		t.Fatalf("post-close events %d", n)
	}
	if n := count(t, f.pool, `SELECT post_close_readings FROM evaluation_states WHERE assignment_id = $1`, f.assign.ID); n != 2 {
		t.Fatalf("post-close count %d", n)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM rule_evaluations`); n != evals {
		t.Fatal("post-close data was evaluated")
	}

	// Replay from scratch (state lost): the final evaluation is made again
	// and matches the existing alerts; nothing new opens.
	if _, err := f.pool.Exec(ctx, `DELETE FROM evaluation_states WHERE assignment_id = $1`, f.assign.ID); err != nil {
		t.Fatal(err)
	}
	if res := f.step(t, 140); !res.Finalized || res.AlertsOpened != 0 {
		t.Fatalf("replay %+v", res)
	}
	if as := f.alerts(t); len(as) != 2 {
		t.Fatalf("alerts after replay %+v", as)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE type = 'alert.opened'`); n != 2 {
		t.Fatalf("alert.opened events %d", n)
	}
}

func TestEvaluatorDueAndGuards(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	f.write(t, evalReading(f.sensor, 0, 0, 9900, 0.1), evalReading(f.sensor, 1, 30, 9900, 30.1))

	due, err := f.es.Due(ctx, minute(40), 10)
	if err != nil || len(due) != 1 || due[0] != f.assign.ID {
		t.Fatalf("due %v %v", due, err)
	}
	// Not started yet: not due.
	if due, _ := f.es.Due(ctx, minute(-1), 10); len(due) != 0 {
		t.Fatalf("due before start %v", due)
	}
	w := evaluator.New(f.es, f.policy, func() time.Time { return minute(40) }, nil)
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Window [0, 25): the 9.9 °C reading at 0 is followed by a gap, so the
	// excursion's length is unknown (indeterminate, no alert); the gap alerts.
	if s := w.Stats(); s.Evaluations != 1 || s.AlertsOpened != 1 {
		t.Fatalf("stats %+v", s)
	}

	for name, stmt := range map[string]string{
		"evaluations are append-only": `UPDATE rule_evaluations SET readings = readings + 1`,
		"alerts are never deleted":    `DELETE FROM alerts`,
		"alert identity":              `UPDATE alerts SET episode_key = 'x'`,
		"alert bounds only widen":     `UPDATE alerts SET episode_start = episode_start + interval '1 minute'`,
		"outbox events are kept":      `DELETE FROM outbox_events`,
	} {
		if _, err := f.pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%s: %s accepted", name, stmt)
		}
	}
	if _, err := f.pool.Exec(ctx, `UPDATE outbox_events SET published_at = now()`); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE outbox_events SET published_at = now()`); err == nil {
		t.Fatal("published twice")
	}
	// Planned or canceled shipments are never due.
	if n := count(t, f.pool, `SELECT count(*) FROM evaluation_states`); n != 1 {
		t.Fatalf("states %d", n)
	}
}
