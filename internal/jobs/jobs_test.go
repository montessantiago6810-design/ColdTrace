package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace/noop"
)

// memStore is an in-memory Store with the same rules as store.JobStore.
type memStore struct {
	mu   sync.Mutex
	jobs map[int64]*memJob
	next int64
}

type memJob struct {
	Job
	status   Status
	runAfter time.Time
	owner    string
	until    time.Time
	lastErr  string
}

func newMem() *memStore { return &memStore{jobs: map[int64]*memJob{}} }

func (m *memStore) add(kind string, max int, at time.Time) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	m.jobs[m.next] = &memJob{Job: Job{ID: m.next, OrgID: uuid.New(), Kind: kind, Payload: json.RawMessage(`{}`), MaxAttempts: max, CreatedAt: at},
		status: StatusQueued, runAfter: at}
	return m.next
}

func (m *memStore) Claim(_ context.Context, req ClaimRequest) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for id := int64(1); id <= m.next && len(out) < req.Limit; id++ {
		j := m.jobs[id]
		if !slices.Contains(req.Kinds, j.Kind) {
			continue
		}
		expired := j.status == StatusRunning && j.until.Before(req.Now)
		if expired && j.Attempt >= j.MaxAttempts {
			j.status, j.owner, j.lastErr = StatusDead, "", "lease expired"
			continue
		}
		if (j.status == StatusQueued && !j.runAfter.After(req.Now)) || expired {
			j.status, j.owner, j.until = StatusRunning, req.Owner, req.Now.Add(req.Lease)
			j.Attempt++
			out = append(out, j.Job)
		}
	}
	return out, nil
}

func (m *memStore) Succeed(_ context.Context, id int64, owner string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if j.status != StatusRunning || j.owner != owner {
		return ErrLeaseLost
	}
	j.status, j.owner = StatusSucceeded, ""
	return nil
}

func (m *memStore) Fail(_ context.Context, id int64, owner string, _ time.Time, retryAt *time.Time, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[id]
	if j.status != StatusRunning || j.owner != owner {
		return ErrLeaseLost
	}
	j.owner, j.lastErr = "", reason
	if retryAt == nil {
		j.status = StatusDead
	} else {
		j.status, j.runAfter = StatusQueued, *retryAt
	}
	return nil
}

func (m *memStore) get(id int64) memJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.jobs[id]
}

func TestBackoff(t *testing.T) {
	b := Backoff{Base: 30 * time.Second, Max: 10 * time.Minute}
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i, w := range want {
		if got := b.Delay(i + 1); got != w {
			t.Errorf("Delay(%d) = %s, want %s", i+1, got, w)
		}
	}
	if b.Delay(0) != 30*time.Second || b.Delay(1000) != 10*time.Minute {
		t.Error("out-of-range attempts")
	}
}

func TestReason(t *testing.T) {
	if got := Reason(errors.New("smtp:\r\n  550\tmailbox full")); got != "smtp: 550 mailbox full" {
		t.Fatalf("got %q", got)
	}
	long := Reason(errors.New(strings.Repeat("é", 400)))
	if r := []rune(long); len(r) != MaxReasonLength || !strings.HasSuffix(long, "…") {
		t.Fatalf("length %d", len(r))
	}
	if Reason(errors.New("\n")) != "error" {
		t.Fatal("blank reason")
	}
}

func TestPermanent(t *testing.T) {
	base := errors.New("bad payload")
	p := Permanent(base)
	if !IsPermanent(p) || !errors.Is(p, base) || p.Error() != "bad payload" || Permanent(nil) != nil {
		t.Fatal("permanent wrapping")
	}
	if IsPermanent(base) || !IsPermanent(errors.Join(errors.New("x"), p)) {
		t.Fatal("permanence detection")
	}
}

func newTestRunner(t *testing.T, s Store, h map[string]Handler, reader *sdkmetric.ManualReader) *Runner {
	t.Helper()
	r, err := NewRunner(s, h, Options{Owner: "w1", Lease: time.Minute, Timeout: 50 * time.Millisecond,
		Backoff:       Backoff{Base: time.Minute, Max: time.Hour},
		MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), TracerProvider: noop.NewTracerProvider()})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func counts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "coldtrace.jobs.attempts" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				kind, _ := dp.Attributes.Value("kind")
				outcome, _ := dp.Attributes.Value("outcome")
				out[kind.AsString()+"/"+outcome.AsString()] += dp.Value
			}
		}
	}
	return out
}

func TestRunnerRetriesThenDeadLetters(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	st := newMem()
	ok, flaky, broken, permanent, slow, orphan := st.add("ok", 3, t0), st.add("flaky", 3, t0), st.add("broken", 2, t0),
		st.add("permanent", 5, t0), st.add("slow", 2, t0), st.add("unknown_kind", 3, t0)
	_ = orphan
	calls := map[string]int{}
	var mu sync.Mutex
	call := func(k string) int { mu.Lock(); defer mu.Unlock(); calls[k]++; return calls[k] }
	reader := sdkmetric.NewManualReader()
	r := newTestRunner(t, st, map[string]Handler{
		"ok": func(context.Context, Job) error { call("ok"); return nil },
		"flaky": func(context.Context, Job) error {
			if call("flaky") < 2 {
				return errors.New("smtp down")
			}
			return nil
		},
		"broken":    func(context.Context, Job) error { call("broken"); return errors.New("still down") },
		"permanent": func(context.Context, Job) error { call("permanent"); return Permanent(errors.New("alert gone")) },
		"slow": func(ctx context.Context, j Job) error {
			if call("slow") == 1 {
				panic("boom")
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}, reader)

	res, err := r.RunOnce(context.Background(), t0, 10)
	if err != nil || res != (Result{Claimed: 5, Succeeded: 1, Retried: 3, Dead: 1}) {
		t.Fatalf("pass 1: %+v %v", res, err)
	}
	// The unknown kind is not claimed by this runner at all.
	if st.get(orphan).status != StatusQueued {
		t.Fatal("job of another kind claimed")
	}
	if j := st.get(permanent); j.status != StatusDead || j.lastErr != "alert gone" || j.Attempt != 1 {
		t.Fatalf("permanent: %+v", j)
	}
	if j := st.get(slow); j.status != StatusQueued || !strings.Contains(j.lastErr, "panicked: boom") {
		t.Fatalf("panic: %+v", j)
	}
	// Nothing is due before the backoff ends.
	if res, _ := r.RunOnce(context.Background(), t0.Add(30*time.Second), 10); res.Claimed != 0 {
		t.Fatalf("claimed %d before the backoff", res.Claimed)
	}
	// Retry after the first backoff step, counted from when the attempt ended.
	if j := st.get(flaky); j.runAfter.Before(t0.Add(time.Minute)) || j.runAfter.After(t0.Add(time.Minute+time.Second)) {
		t.Fatalf("first retry at %s", j.runAfter)
	}
	res, err = r.RunOnce(context.Background(), t0.Add(2*time.Minute), 10)
	if err != nil || res != (Result{Claimed: 3, Succeeded: 1, Dead: 2}) {
		t.Fatalf("pass 2: %+v %v", res, err)
	}
	if j := st.get(broken); j.status != StatusDead || j.Attempt != 2 || j.lastErr != "still down" {
		t.Fatalf("broken: %+v", j)
	}
	if j := st.get(slow); j.status != StatusDead || !strings.Contains(j.lastErr, "deadline exceeded") {
		t.Fatalf("timeout: %+v", j)
	}
	if st.get(ok).status != StatusSucceeded || st.get(flaky).status != StatusSucceeded || calls["ok"] != 1 {
		t.Fatal("successful jobs")
	}
	want := map[string]int64{"ok/succeeded": 1, "flaky/retry": 1, "flaky/succeeded": 1, "broken/retry": 1, "broken/dead": 1,
		"permanent/dead": 1, "slow/retry": 1, "slow/dead": 1}
	got := counts(t, reader)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("metric %s = %d, want %d (all %v)", k, got[k], v, got)
		}
	}
}

func TestRunnerExpiredLeaseIsTakenOver(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	st := newMem()
	id := st.add("notify", 2, t0)
	// Worker w0 claims and dies.
	if got, _ := st.Claim(context.Background(), ClaimRequest{Kinds: []string{"notify"}, Owner: "w0", Now: t0, Lease: time.Minute, Limit: 1}); len(got) != 1 {
		t.Fatal("claim")
	}
	ran := 0
	r := newTestRunner(t, st, map[string]Handler{"notify": func(context.Context, Job) error { ran++; return nil }}, sdkmetric.NewManualReader())
	if res, _ := r.RunOnce(context.Background(), t0.Add(30*time.Second), 10); res.Claimed != 0 {
		t.Fatal("lease taken over before it expired")
	}
	res, err := r.RunOnce(context.Background(), t0.Add(2*time.Minute), 10)
	if err != nil || res.Succeeded != 1 || ran != 1 || st.get(id).Attempt != 2 {
		t.Fatalf("takeover: %+v %v attempt %d", res, err, st.get(id).Attempt)
	}
	// The dead worker's late outcome is refused.
	if err := st.Succeed(context.Background(), id, "w0", t0); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("late outcome: %v", err)
	}
}

func TestRunnerLeaseLostIsNotAnError(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	st := newMem()
	id := st.add("notify", 3, t0)
	r := newTestRunner(t, st, map[string]Handler{"notify": func(context.Context, Job) error {
		// Another worker takes the job over while this one is busy.
		st.mu.Lock()
		st.jobs[id].owner = "w2"
		st.mu.Unlock()
		return nil
	}}, sdkmetric.NewManualReader())
	res, err := r.RunOnce(context.Background(), t0, 10)
	if err != nil || res.Claimed != 1 || res.Succeeded != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestNewRunnerValidates(t *testing.T) {
	h := map[string]Handler{"x": func(context.Context, Job) error { return nil }}
	if _, err := NewRunner(newMem(), nil, Options{Owner: "w"}); err == nil {
		t.Error("no handlers accepted")
	}
	if _, err := NewRunner(newMem(), h, Options{}); err == nil {
		t.Error("no owner accepted")
	}
	if _, err := NewRunner(newMem(), h, Options{Owner: "w", Lease: time.Second, Timeout: time.Minute}); err == nil {
		t.Error("timeout longer than the lease accepted")
	}
	if _, err := NewRunner(newMem(), h, Options{Owner: "w"}); err != nil {
		t.Errorf("defaults: %v", err)
	}
}
