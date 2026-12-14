package evaluator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

var t0 = time.Date(2027, 3, 4, 14, 0, 0, 0, time.UTC)

func at(min float64) time.Time { return t0.Add(time.Duration(min * float64(time.Minute))) }

func tp(t time.Time) *time.Time { return &t }

func TestDefaultPolicyIsValid(t *testing.T) {
	if err := DefaultPolicy().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := DefaultPolicy()
	bad.IdleTimeout = bad.AllowedLateness - time.Minute
	bad.ExpectedInterval = 90 * time.Second
	bad.Batch = 0
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid policy accepted")
	}
	if got := DefaultPolicy().Params().GapThreshold; got != 3*time.Minute {
		t.Fatalf("gap threshold %s", got)
	}
}

func TestWatermark(t *testing.T) {
	p := DefaultPolicy() // lateness 5 min, idle 15 min
	now := at(60)
	cases := []struct {
		name             string
		newest, previous *time.Time
		want             time.Time
	}{
		{"no readings: idle advance", nil, nil, at(45)},
		{"fresh reading holds it back by the lateness", tp(at(59.5)), nil, at(54)},
		{"silent sensor: idle advance wins", tp(at(30)), nil, at(45)},
		{"device clock ahead is clamped to now", tp(at(90)), nil, at(55)},
		{"never moves backwards", tp(at(40)), tp(at(57)), at(57)},
	}
	for _, c := range cases {
		if got := p.Watermark(now, c.newest, c.previous); !got.Equal(c.want) {
			t.Errorf("%s: got %s, want %s", c.name, got.Format(time.TimeOnly), c.want.Format(time.TimeOnly))
		}
	}
}

func TestWindow(t *testing.T) {
	period := Period{From: at(0), To: tp(at(120))}
	if s, e, ok := Window(period, at(50)); !ok || !s.Equal(at(0)) || !e.Equal(at(50)) {
		t.Fatalf("open part: %s %s %t", s, e, ok)
	}
	if _, e, _ := Window(period, at(500)); !e.Equal(at(120)) {
		t.Fatalf("watermark past the period end: %s", e)
	}
	if _, _, ok := Window(period, at(0)); ok {
		t.Fatal("empty window reported")
	}
	if _, e, _ := Window(Period{From: at(0)}, at(0).Add(2*rules.MaxWindow)); !e.Equal(at(0).Add(rules.MaxWindow)) {
		t.Fatalf("not capped: %s", e)
	}
	// Final window: the whole period, or up to the close for an open one.
	if _, e, ok := FinalWindow(period, at(200)); !ok || !e.Equal(at(120)) {
		t.Fatalf("final: %s", e)
	}
	if _, e, _ := FinalWindow(Period{From: at(0)}, at(200)); !e.Equal(at(200)) {
		t.Fatalf("final open: %s", e)
	}
}

func rd(seq int64, min float64, temp int32, receivedMin float64) Reading {
	return Reading{Reading: rules.Reading{Seq: seq, MeasuredAt: at(min), TempCMilli: temp}, ReceivedAt: at(receivedMin)}
}

func TestLateReadings(t *testing.T) {
	rs := []Reading{rd(1, 1, 5000, 1), rd(2, 2, 5000, 30), rd(3, 25, 5000, 31), rd(4, 26, 5000, 26)}
	if n := LateReadings(rs, nil, nil); n != 0 {
		t.Fatalf("first evaluation: %d", n)
	}
	// Previous evaluation covered [0, 20) and had seen readings up to 26.
	if n := LateReadings(rs, tp(at(20)), tp(at(26))); n != 1 {
		t.Fatalf("late = %d, want 1 (seq 2)", n)
	}
}

func evalOf(t *testing.T, end float64, rs ...Reading) rules.Evaluation {
	t.Helper()
	in := rules.Input{
		Limits:      rules.Limits{MinCMilli: 2000, MaxCMilli: 8000, MaxExcursionMin: 10, MaxCumulativeMin: 30},
		Params:      DefaultPolicy().Params(),
		WindowStart: at(0), WindowEnd: at(end),
	}
	for _, r := range rs {
		in.Readings = append(in.Readings, r.Reading)
	}
	ev, err := rules.Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// series returns one reading per minute from `from` to `to` (exclusive)
// at temp, numbered from seq.
func series(seq int64, from, to int, temp int32) []Reading {
	var out []Reading
	for m := from; m < to; m++ {
		out = append(out, rd(seq, float64(m), temp, float64(m)))
		seq++
	}
	return out
}

func TestOutcomeDigestIgnoresGrowthOnly(t *testing.T) {
	rs := append(series(0, 0, 10, 5000), series(10, 10, 14, 9000)...)
	a := OutcomeDigest(evalOf(t, 14, rs...))
	rs = append(rs, series(14, 14, 18, 9000)...) // the open episode grows, still under 10 min
	b := OutcomeDigest(evalOf(t, 18, rs...))
	if a != b {
		t.Fatal("a growing open episode changed the outcome digest")
	}
	rs = append(rs, series(18, 18, 22, 9000)...) // now over the limit
	if c := OutcomeDigest(evalOf(t, 22, rs...)); c == b {
		t.Fatal("crossing the duration limit kept the outcome digest")
	}
}

func TestInputDigest(t *testing.T) {
	l := rules.Limits{MinCMilli: 2000, MaxCMilli: 8000}
	p := DefaultPolicy().Params()
	rs := series(0, 0, 5, 5000)
	a := InputDigest("p", 1, l, p, at(0), at(5), rs)
	if a != InputDigest("p", 1, l, p, at(0), at(5), series(0, 0, 5, 5000)) {
		t.Fatal("not deterministic")
	}
	rs[2].TempCMilli++
	for name, d := range map[string][32]byte{
		"reading": InputDigest("p", 1, l, p, at(0), at(5), rs),
		"version": InputDigest("p", 2, l, p, at(0), at(5), series(0, 0, 5, 5000)),
		"window":  InputDigest("p", 1, l, p, at(0), at(6), series(0, 0, 5, 5000)),
	} {
		if d == a {
			t.Errorf("%s change kept the digest", name)
		}
	}
	// When a reading was received does not change the evaluation.
	late := series(0, 0, 5, 5000)
	late[1].ReceivedAt = at(99)
	if InputDigest("p", 1, l, p, at(0), at(5), late) != a {
		t.Fatal("received_at changed the digest")
	}
}

func TestCandidates(t *testing.T) {
	// 12 min high (over 10), then a 6-min gap, then 25 min low... cumulative 37 > 30.
	rs := append(series(0, 0, 5, 5000), series(5, 5, 17, 9000)...)
	rs = append(rs, series(17, 17, 18, 5000)...)
	rs = append(rs, series(18, 24, 49, 1000)...)
	ev := evalOf(t, 50, rs...)
	cs := Candidates(ev)
	got := map[string]Candidate{}
	for _, c := range cs {
		got[c.RuleID+" "+c.Key] = c
	}
	high := got["R-EXC-DUR-10 high@"+at(5).Format(time.RFC3339Nano)]
	low := got["R-EXC-DUR-10 low@"+at(24).Format(time.RFC3339Nano)]
	gap := got["R-GAP-3 gap@"+at(17).Format(time.RFC3339Nano)]
	cum := got["R-EXC-CUM-30 window"]
	if len(cs) != 4 || high.Direction != rules.High || *high.ObservedMs != 12*60_000 || low.Direction != rules.Low ||
		!gap.End.Equal(at(24)) || cum.ObservedMs == nil {
		t.Fatalf("candidates %+v", cs)
	}
	// R-THR never alerts.
	for _, c := range cs {
		if c.Rule == rules.RuleThreshold {
			t.Fatal("threshold candidate")
		}
	}
}

func TestMatch(t *testing.T) {
	alerts := []Alert{
		{ID: "a", RuleID: "R-EXC-DUR-10", Direction: rules.High, Key: "high@x", Start: at(5), End: at(17)},
		{ID: "b", RuleID: "R-GAP-3", Key: "gap@y", Start: at(17), End: at(24)},
		{ID: "c", RuleID: "R-EXC-CUM-30", Key: WindowKey, Start: at(0), End: at(50)},
	}
	cases := []struct {
		name string
		c    Candidate
		want int
	}{
		{"late reading moved the start earlier", Candidate{RuleID: "R-EXC-DUR-10", Direction: rules.High, Key: "high@z", Start: at(3), End: at(17)}, 0},
		{"split: second half overlaps", Candidate{RuleID: "R-EXC-DUR-10", Direction: rules.High, Key: "high@w", Start: at(11), End: at(17)}, 0},
		{"other direction", Candidate{RuleID: "R-EXC-DUR-10", Direction: rules.Low, Key: "low@x", Start: at(5), End: at(17)}, -1},
		{"later episode touching the end", Candidate{RuleID: "R-EXC-DUR-10", Direction: rules.High, Key: "high@v", Start: at(17), End: at(30)}, -1},
		{"gap shrunk by buffered readings", Candidate{RuleID: "R-GAP-3", Key: "gap@q", Start: at(20), End: at(24)}, 1},
		{"whole-period rule by key", Candidate{RuleID: "R-EXC-CUM-30", Key: WindowKey, Start: at(0), End: at(90)}, 2},
		{"another rule id (new profile limit)", Candidate{RuleID: "R-EXC-CUM-60", Key: WindowKey, Start: at(0), End: at(90)}, -1},
	}
	for _, c := range cases {
		if got := Match(alerts, c.c); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
	s, e := Widen(alerts[0], Candidate{Start: at(3), End: at(12)})
	if !s.Equal(at(3)) || !e.Equal(at(17)) {
		t.Fatalf("widen %s %s", s, e)
	}
}

type fakeStore struct {
	due   []uuid.UUID
	fail  uuid.UUID
	steps int
}

func (f *fakeStore) Due(context.Context, time.Time, int) ([]uuid.UUID, error) { return f.due, nil }

func (f *fakeStore) Step(_ context.Context, id uuid.UUID, _ time.Time, _ Policy) (StepResult, error) {
	f.steps++
	if id == f.fail {
		return StepResult{}, errors.New("boom")
	}
	wm := t0.Add(-7 * time.Minute)
	return StepResult{Evaluated: true, Trigger: TriggerWatermark, AlertsOpened: 1, Watermark: &wm}, nil
}

func TestRunOnceSkipsFailingAssignment(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	fs := &fakeStore{due: []uuid.UUID{a, b, c}, fail: b}
	w := New(fs, DefaultPolicy(), func() time.Time { return t0 }, nil)
	if err := w.RunOnce(context.Background()); err == nil {
		t.Fatal("error not reported")
	}
	if s := w.Stats(); fs.steps != 3 || s.Evaluations != 2 || s.AlertsOpened != 2 || s.Errors != 1 {
		t.Fatalf("steps %d, stats %+v", fs.steps, s)
	}
}

func TestRunOnceRecordsLagAndSteps(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	fs := &fakeStore{due: []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}}
	fs.fail = fs.due[1]
	w := New(fs, DefaultPolicy(), func() time.Time { return t0 }, nil).
		WithTelemetry(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), noop.NewTracerProvider())
	_ = w.RunOnce(context.Background())
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	steps := map[string]int64{}
	var lag metricdata.HistogramDataPoint[float64]
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case "coldtrace.evaluator.steps":
				for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
					v, _ := dp.Attributes.Value("outcome")
					steps[v.AsString()] = dp.Value
				}
			case "coldtrace.evaluator.lag":
				lag = m.Data.(metricdata.Histogram[float64]).DataPoints[0]
			}
		}
	}
	if steps["ok"] != 2 || steps["error"] != 1 || lag.Count != 2 || lag.Sum != 840 {
		t.Fatalf("steps %v, lag count %d sum %v", steps, lag.Count, lag.Sum)
	}
}
