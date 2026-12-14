//go:build integration

package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
	"github.com/montessantiago6810-design/coldtrace/internal/pipeline"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

// failingNotifier fails until ok is set.
type failingNotifier struct {
	mu   sync.Mutex
	ok   bool
	sent []int64
}

func (n *failingNotifier) Send(_ context.Context, m alerts.Notification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.ok {
		return errors.New("smtp: 421 service not available\r\ntry later")
	}
	n.sent = append(n.sent, m.EventID)
	return nil
}

func jobRow(t *testing.T, f *evalFixture, id int64) (status string, attempts, maxAttempts int, lastErr string) {
	t.Helper()
	var e *string
	if err := f.pool.QueryRow(context.Background(), `SELECT status, attempts, max_attempts, last_error FROM jobs WHERE id = $1`, id).
		Scan(&status, &attempts, &maxAttempts, &e); err != nil {
		t.Fatal(err)
	}
	if e != nil {
		lastErr = *e
	}
	return status, attempts, maxAttempts, lastErr
}

func TestNotifyJobsRetryDeadLetterAndRequeue(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	a := openExcursionAlert(t, f)
	js := store.NewJobStore(f.pool)
	if n, err := js.QueueOutbox(ctx, alerts.JobKindNotify, 100, 2, minute(31)); n != 1 || err != nil {
		t.Fatalf("queue %d %v", n, err)
	}
	var id int64
	var payload []byte
	if err := f.pool.QueryRow(ctx, `SELECT id, payload FROM jobs WHERE kind = 'notify'`).Scan(&id, &payload); err != nil {
		t.Fatal(err)
	}
	ev, err := alerts.EventFromJob(jobs.Job{OrgID: f.nordic.ID, Payload: payload})
	if err != nil || ev.Type != alerts.TypeAlertOpened || !strings.Contains(string(ev.Payload), a.ID.String()) {
		t.Fatalf("payload %s: %+v %v", payload, ev, err)
	}

	nt := &failingNotifier{}
	r, err := jobs.NewRunner(js, map[string]jobs.Handler{alerts.JobKindNotify: alerts.NewRelay(store.NewAlertStore(f.pool), nt, nil).Handler()},
		jobs.Options{Owner: "w1", Backoff: jobs.Backoff{Base: time.Minute, Max: time.Hour}})
	if err != nil {
		t.Fatal(err)
	}
	// Attempt 1 fails → queued again a minute later.
	if res, err := r.RunOnce(ctx, minute(31), 10); err != nil || res.Retried != 1 {
		t.Fatalf("attempt 1: %+v %v", res, err)
	}
	if st, n, _, e := jobRow(t, f, id); st != "queued" || n != 1 || e != "smtp: 421 service not available try later" {
		t.Fatalf("after 1: %s %d %q", st, n, e)
	}
	if res, _ := r.RunOnce(ctx, minute(31.5), 10); res.Claimed != 0 {
		t.Fatal("claimed during the backoff")
	}
	// Attempt 2 (the last) fails → dead.
	if res, err := r.RunOnce(ctx, minute(33), 10); err != nil || res.Dead != 1 {
		t.Fatalf("attempt 2: %+v %v", res, err)
	}
	if st, n, _, _ := jobRow(t, f, id); st != "dead" || n != 2 {
		t.Fatalf("after 2: %s %d", st, n)
	}
	h, err := store.NewPipelineStore(f.pool).Health(ctx, f.nordic.ID, minute(34), pipeline.DefaultPolicy)
	if err != nil || h.Jobs.Dead != 1 || len(h.Jobs.RecentDead) != 1 || h.Jobs.RecentDead[0].Event != alerts.TypeAlertOpened ||
		h.Jobs.RecentDead[0].Attempts != 2 {
		t.Fatalf("health jobs %+v %v", h.Jobs, err)
	}
	// Another organization cannot see or requeue it; a live job cannot be requeued.
	if err := js.Requeue(ctx, f.fresh.ID, id, 3, minute(35)); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("cross-org requeue: %v", err)
	}
	if h, _ := store.NewPipelineStore(f.pool).Health(ctx, f.fresh.ID, minute(34), pipeline.DefaultPolicy); h.Jobs.Dead != 0 {
		t.Fatal("dead job visible to another organization")
	}
	if err := js.Requeue(ctx, f.nordic.ID, id, 3, minute(35)); err != nil {
		t.Fatal(err)
	}
	if err := js.Requeue(ctx, f.nordic.ID, id, 3, minute(35)); !errors.Is(err, jobs.ErrNotDead) {
		t.Fatalf("second requeue: %v", err)
	}
	if st, n, max, _ := jobRow(t, f, id); st != "queued" || n != 2 || max != 5 {
		t.Fatalf("requeued: %s %d/%d", st, n, max)
	}
	nt.ok = true
	if res, err := r.RunOnce(ctx, minute(35), 10); err != nil || res.Succeeded != 1 || len(nt.sent) != 1 {
		t.Fatalf("after requeue: %+v %v %v", res, err, nt.sent)
	}
}

func TestNotifyJobForMissingAlertDiesAtOnce(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `INSERT INTO outbox_events (org_id, type, aggregate_type, aggregate_id, payload, created_at)
		VALUES ($1, 'alert.opened', 'alert', $2::uuid, jsonb_build_object('alertId', $2::uuid), $3)`, f.nordic.ID, uuid.New(), minute(1)); err != nil {
		t.Fatal(err)
	}
	js := store.NewJobStore(f.pool)
	if _, err := js.QueueOutbox(ctx, alerts.JobKindNotify, 10, 8, minute(1)); err != nil {
		t.Fatal(err)
	}
	r, _ := jobs.NewRunner(js, map[string]jobs.Handler{alerts.JobKindNotify: alerts.NewRelay(store.NewAlertStore(f.pool), &failingNotifier{ok: true}, nil).Handler()},
		jobs.Options{Owner: "w1"})
	if res, err := r.RunOnce(ctx, minute(1), 10); err != nil || res.Dead != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	// Requeued after one of eight attempts: it keeps the seven it had left.
	var id int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM jobs WHERE kind = 'notify'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := js.Requeue(ctx, f.nordic.ID, id, 3, minute(2)); err != nil {
		t.Fatal(err)
	}
	if st, n, max, _ := jobRow(t, f, id); st != "queued" || n != 1 || max != 8 {
		t.Fatalf("requeued: %s %d/%d", st, n, max)
	}
	// A job that used every attempt a job may have cannot be requeued.
	var maxed int64
	if err := f.pool.QueryRow(ctx, `INSERT INTO jobs (org_id, kind, dedupe_key, payload, status, attempts, max_attempts, run_after,
			last_error, created_at, updated_at, finished_at)
		VALUES ($1, 'probe', 'maxed', '{}', 'dead', 100, 100, now(), 'gave up', now(), now(), now()) RETURNING id`, f.nordic.ID).Scan(&maxed); err != nil {
		t.Fatal(err)
	}
	if err := js.Requeue(ctx, f.nordic.ID, maxed, 3, minute(2)); !errors.Is(err, jobs.ErrNoAttemptsLeft) {
		t.Fatalf("maxed: %v", err)
	}
}

func TestJobLeasesAndGuards(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	js := store.NewJobStore(f.pool)
	var ids []int64
	for i := range 6 {
		var id int64
		if err := f.pool.QueryRow(ctx, `INSERT INTO jobs (org_id, kind, dedupe_key, payload, max_attempts, run_after, created_at, updated_at)
			VALUES ($1, 'probe', $2, '{}', 2, $3, $3, $3) RETURNING id`, f.nordic.ID, fmt.Sprint(i), minute(0)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// Six workers claim at once: every job goes to exactly one of them.
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[int64]string{}
	for w := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := js.Claim(ctx, jobs.ClaimRequest{Kinds: []string{"probe"}, Owner: fmt.Sprintf("w%d", w), Now: minute(1), Lease: time.Minute, Limit: 2})
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, j := range got {
				if prev, dup := seen[j.ID]; dup {
					t.Errorf("job %d claimed by %s and w%d", j.ID, prev, w)
				}
				seen[j.ID] = fmt.Sprintf("w%d", w)
				if j.Attempt != 1 || j.MaxAttempts != 2 {
					t.Errorf("job %+v", j)
				}
			}
		}()
	}
	wg.Wait()
	if len(seen) != 6 {
		t.Fatalf("claimed %d jobs", len(seen))
	}
	// The owner finishes one; a stranger cannot.
	if err := js.Succeed(ctx, ids[0], "intruder", minute(1)); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stranger: %v", err)
	}
	if err := js.Succeed(ctx, ids[0], seen[ids[0]], minute(1)); err != nil {
		t.Fatal(err)
	}
	// Leases expire: attempt 2 is taken over by a new worker…
	got, err := js.Claim(ctx, jobs.ClaimRequest{Kinds: []string{"probe"}, Owner: "late", Now: minute(3), Lease: time.Minute, Limit: 10})
	if err != nil || len(got) != 5 || got[0].Attempt != 2 {
		t.Fatalf("takeover %+v %v", got, err)
	}
	// …and the previous owner's outcome is refused.
	if err := js.Fail(ctx, ids[1], seen[ids[1]], minute(3), nil, "late"); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("old owner: %v", err)
	}
	// A lease that expires on the last attempt makes the job dead.
	if got, err := js.Claim(ctx, jobs.ClaimRequest{Kinds: []string{"probe"}, Owner: "later", Now: minute(5), Lease: time.Minute, Limit: 10}); err != nil || len(got) != 0 {
		t.Fatalf("claimed %v %v", got, err)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM jobs WHERE kind = 'probe' AND status = 'dead' AND last_error LIKE 'lease expired%'`); n != 5 {
		t.Fatalf("%d dead after expired last attempts", n)
	}

	// The database guards.
	for name, q := range map[string]string{
		"delete":             `DELETE FROM jobs WHERE id = $1`,
		"change payload":     `UPDATE jobs SET payload = '{"x":1}' WHERE id = $1`,
		"succeeded is final": `UPDATE jobs SET updated_at = updated_at + interval '1 s' WHERE id = $1`,
		"attempts go back":   `UPDATE jobs SET attempts = 0 WHERE id = $1`,
	} {
		if _, err := f.pool.Exec(ctx, q, ids[0]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for name, q := range map[string]string{
		"dead to running":        `UPDATE jobs SET status = 'running', lease_owner = 'x', lease_until = now(), finished_at = NULL WHERE id = $1`,
		"running without lease":  `UPDATE jobs SET status = 'running', finished_at = NULL WHERE id = $1`,
		"dead without reason":    `UPDATE jobs SET last_error = NULL WHERE id = $1`,
		"more attempts than max": `UPDATE jobs SET attempts = 3 WHERE id = $1`,
	} {
		if _, err := f.pool.Exec(ctx, q, ids[1]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO jobs (org_id, kind, dedupe_key, payload, max_attempts, run_after, created_at, updated_at)
		VALUES ($1, 'probe', '0', '{}', 2, now(), now(), now())`, f.nordic.ID); err == nil {
		t.Error("duplicate dedupe key accepted")
	}
}

func TestIngestCountersAndPipelineHealth(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	// Minute 0–9 of the in-transit shipment's sensor, received 2 s late;
	// minute 9 again (duplicate); a revoked device and another
	// organization's device in the same batch.
	var batch []ingest.Reading
	for m := int64(0); m < 10; m++ {
		batch = append(batch, evalReading(f.sensor, m, float64(m), 5000, float64(m)+2.0/60))
	}
	dup := evalReading(f.sensor, 9, 9, 5000, 9.5)
	gone := evalReading(f.gone, 1, 1, 5000, 1.1)
	other := evalReading(f.other, 1, 1, 5000, 1.2)
	f.write(t, batch...)
	f.write(t, dup, gone, other)

	var rows []string
	r, err := f.pool.Query(ctx, `SELECT org_id = $1, hour, received, inserted, duplicates, dropped FROM ingest_counters ORDER BY org_id = $1 DESC`, f.nordic.ID)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var nordic bool
		var hour time.Time
		var rec, ins, dupN, drop int64
		if err := r.Scan(&nordic, &hour, &rec, &ins, &dupN, &drop); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, fmt.Sprintf("%v %s %d/%d/%d/%d", nordic, hour.UTC().Format("15:04"), rec, ins, dupN, drop))
	}
	r.Close()
	if strings.Join(rows, "; ") != "true 14:00 12/10/1/1; false 14:00 1/1/0/0" {
		t.Fatalf("counters %v", rows)
	}
	// The sum CHECK holds the counters together.
	if _, err := f.pool.Exec(ctx, `UPDATE ingest_counters SET dropped = dropped + 1 WHERE org_id = $1`, f.nordic.ID); err == nil {
		t.Fatal("inconsistent counters accepted")
	}

	// At minute 12: live readings over the last 15 min, lag 2 s.
	now := minute(12)
	*f.clock = now
	if _, err := f.es.Step(ctx, f.assign.ID, now, f.policy); err != nil {
		t.Fatal(err)
	}
	ps := store.NewPipelineStore(f.pool)
	h, err := ps.Health(ctx, f.nordic.ID, now, pipeline.DefaultPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if h.Ingest.LiveReadings != 10 || h.Ingest.LagP95 == nil || *h.Ingest.LagP95 != 2*time.Second ||
		h.Ingest.LastReceivedAt == nil || !h.Ingest.LastReceivedAt.Equal(minute(9).Add(2*time.Second)) {
		t.Fatalf("ingest %+v", h.Ingest)
	}
	if tot := h.Ingest.Totals(); tot.Received != 12 || tot.Dropped != 1 || tot.Duplicates != 1 {
		t.Fatalf("totals %+v", tot)
	}
	if h.Evaluator.Live != 1 || h.Evaluator.NeverChecked != 0 || h.Evaluator.OldestCheckAt == nil || !h.Evaluator.OldestCheckAt.Equal(now) {
		t.Fatalf("evaluator %+v", h.Evaluator)
	}
	if h.Devices.Watched != 1 || h.Devices.StaleCount != 0 {
		t.Fatalf("devices %+v", h.Devices)
	}
	overall, checks := pipeline.DefaultPolicy.Assess(h)
	if overall != pipeline.StatusWarning { // the dropped reading
		t.Fatalf("overall %s %+v", overall, checks)
	}

	// Half an hour later nothing new arrived: the sensor is stale, the
	// evaluator has not looked again.
	later := minute(40)
	h, err = ps.Health(ctx, f.nordic.ID, later, pipeline.DefaultPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if h.Devices.StaleCount != 1 || len(h.Devices.Stale) != 1 || h.Devices.Stale[0].Serial != "RD-0001" ||
		h.Devices.Stale[0].ShipmentReference != "EV-1" || !h.Devices.Stale[0].LastReadingAt.Equal(minute(9)) {
		t.Fatalf("stale %+v", h.Devices)
	}
	if h.Ingest.LiveReadings != 0 {
		t.Fatalf("live readings %d", h.Ingest.LiveReadings)
	}
	overall, checks = pipeline.DefaultPolicy.Assess(h)
	byID := map[string]pipeline.Status{}
	for _, c := range checks {
		byID[c.ID] = c.Status
	}
	if overall != pipeline.StatusCritical || byID[pipeline.CheckEvaluator] != pipeline.StatusCritical ||
		byID[pipeline.CheckStaleSensors] != pipeline.StatusWarning || byID[pipeline.CheckIngestLag] != pipeline.StatusIdle {
		t.Fatalf("overall %s %v", overall, byID)
	}
	// The other organization sees only its own figures.
	h, err = ps.Health(ctx, f.fresh.ID, now, pipeline.DefaultPolicy)
	if err != nil || h.Devices.Watched != 0 || h.Evaluator.Live != 0 || h.Ingest.Totals().Received != 1 || h.Ingest.LiveReadings != 0 {
		t.Fatalf("fresh %+v %v", h, err)
	}
}
