//go:build integration

package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// openExcursionAlert writes 12 minutes at 8.5 °C (limit 8 °C for 10 min;
// the MKT stays below its limit) and runs the evaluator: one R-EXC-DUR
// alert, opened at minute 30.
func openExcursionAlert(t *testing.T, f *evalFixture) alerts.Detail {
	t.Helper()
	var batch []ingest.Reading
	for m := int64(0); m < 26; m++ {
		temp := int32(5000)
		if m >= 8 && m < 20 {
			temp = 8500
		}
		batch = append(batch, evalReading(f.sensor, m, float64(m), temp, float64(m)+0.05))
	}
	f.write(t, batch...)
	if res := f.step(t, 30); res.AlertsOpened != 1 {
		t.Fatalf("step %+v", res)
	}
	as := store.NewAlertStore(f.pool)
	list, err := as.List(context.Background(), alerts.ListFilter{OrgID: f.nordic.ID, Limit: 10})
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}
	d, err := as.Get(context.Background(), f.nordic.ID, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAlertEscalationOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	as := store.NewAlertStore(f.pool)
	a := openExcursionAlert(t, f)
	if a.Status != alerts.StatusOpen || a.Version != 1 || a.EscalationLevel != 0 || a.ShipmentReference != "EV-1" ||
		a.DeviceSerial != "RD-0001" || !a.OpenedAt.Equal(minute(30)) {
		t.Fatalf("opened %+v", a.Alert)
	}
	p := alerts.DefaultEscalation()

	// Not due before 15 minutes; then level 1 exactly once.
	if n, err := as.Escalate(ctx, p, minute(44), 10); n != 0 || err != nil {
		t.Fatalf("early escalation %d %v", n, err)
	}
	if n, err := as.Escalate(ctx, p, minute(45), 10); n != 1 || err != nil {
		t.Fatalf("level 1: %d %v", n, err)
	}
	if n, _ := as.Escalate(ctx, p, minute(50), 10); n != 0 {
		t.Fatalf("level 1 again: %d", n)
	}

	// Four alerters race past the second step: level 2 is reached once.
	var wg sync.WaitGroup
	total := make([]int, 4)
	for i := range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := store.NewAlertStore(f.pool).Escalate(ctx, p, minute(95), 10)
			if err != nil {
				t.Error(err)
			}
			total[i] = n
		}()
	}
	wg.Wait()
	if sum := total[0] + total[1] + total[2] + total[3]; sum != 1 {
		t.Fatalf("racing escalations raised %d levels (%v)", sum, total)
	}
	d, _ := as.Get(ctx, f.nordic.ID, a.ID)
	if d.EscalationLevel != 2 || d.Version != 1 || len(d.Events) != 2 || d.Events[0].Level != 1 || d.Events[1].Level != 2 ||
		d.Events[1].Actor != nil {
		t.Fatalf("after escalation %+v", d)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE type = 'alert.escalated' AND aggregate_id = $1`, a.ID); n != 2 {
		t.Fatalf("escalation events %d", n)
	}
	if n, _ := as.Escalate(ctx, p, minute(10_000), 10); n != 0 {
		t.Fatalf("escalated past the last level: %d", n)
	}
	// The unique (alert, level) index refuses a level reached twice.
	_, err := f.pool.Exec(ctx, `INSERT INTO alert_events (org_id, alert_id, type, version, level, at) VALUES ($1, $2, 'escalated', 1, 2, now())`,
		f.nordic.ID, a.ID)
	wantConstraint(t, err, "alert_events_level_once")
}

func TestAlertEscalationCatchesUpAfterDowntime(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	as := store.NewAlertStore(f.pool)
	a := openExcursionAlert(t, f)
	// The alerter was down for two hours: both levels are due at once. Each
	// level is recorded and notified on its own.
	if n, err := as.Escalate(ctx, alerts.DefaultEscalation(), minute(150), 10); n != 2 || err != nil {
		t.Fatalf("catch up %d %v", n, err)
	}
	d, _ := as.Get(ctx, f.nordic.ID, a.ID)
	if d.EscalationLevel != 2 || len(d.Events) != 2 {
		t.Fatalf("%+v", d)
	}
}

func TestAlertAcknowledgmentOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	as := store.NewAlertStore(f.pool)
	svc := alerts.NewService(as, func() time.Time { return minute(40) })
	a := openExcursionAlert(t, f)
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")

	// Six people acknowledge from the same page at once: one wins.
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = svc.Apply(ctx, f.nordic.ID, a.ID, f.dana, alerts.ActionAcknowledge, alerts.Input{Version: 1, Note: "on it"})
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case errors.Is(err, alerts.ErrStaleVersion):
		default:
			t.Fatalf("racing acknowledge: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d acknowledgments won", won)
	}
	d, _ := as.Get(ctx, f.nordic.ID, a.ID)
	if d.Status != alerts.StatusAcknowledged || d.Version != 2 || d.AckNote != "on it" || *d.AcknowledgedBy != f.dana ||
		len(d.Events) != 1 || d.Events[0].Type != alerts.EventAcknowledged {
		t.Fatalf("acknowledged %+v", d)
	}

	// Acknowledged alerts never escalate.
	if n, _ := as.Escalate(ctx, alerts.DefaultEscalation(), minute(500), 10); n != 0 {
		t.Fatalf("acknowledged alert escalated: %d", n)
	}
	// Another organization does not see it.
	if _, err := svc.Apply(ctx, f.fresh.ID, a.ID, f.dana, alerts.ActionResolve, alerts.Input{Version: 2, Note: "x"}); !errors.Is(err, alerts.ErrNotFound) {
		t.Fatalf("cross-org resolve: %v", err)
	}
	if _, err := svc.Apply(ctx, f.nordic.ID, a.ID, quinn.ID, alerts.ActionAcknowledge, alerts.Input{Version: 2}); !errors.Is(err, alerts.ErrInvalidTransition) {
		t.Fatalf("acknowledge twice: %v", err)
	}
	d, err := svc.Apply(ctx, f.nordic.ID, a.ID, quinn.ID, alerts.ActionResolve, alerts.Input{Version: 2, Note: "Released after stability review"})
	if err != nil || d.Status != alerts.StatusResolved || d.Version != 3 || len(d.Events) != 2 {
		t.Fatalf("resolve %+v %v", d, err)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE aggregate_id = $1 AND type IN ('alert.acknowledged', 'alert.resolved')`, a.ID); n != 2 {
		t.Fatalf("lifecycle events %d", n)
	}

	// Late data still widens a resolved alert's episode; the lifecycle stays.
	if _, err := f.pool.Exec(ctx, `UPDATE alerts SET episode_end = episode_end + interval '1 minute' WHERE id = $1`, a.ID); err != nil {
		t.Fatalf("widen resolved alert: %v", err)
	}

	// The guard trigger and CHECKs refuse what the API never does.
	for name, stmt := range map[string]string{
		"reopen":                      `UPDATE alerts SET status = 'open', version = version + 1, resolved_at = NULL, resolved_by = NULL, resolution_note = NULL, acknowledged_at = NULL, acknowledged_by = NULL, ack_note = NULL`,
		"version without status":      `UPDATE alerts SET version = version + 1`,
		"rewrite resolution":          `UPDATE alerts SET resolution_note = 'changed'`,
		"rewrite acknowledgment":      `UPDATE alerts SET ack_note = 'changed'`,
		"escalate resolved":           `UPDATE alerts SET escalation_level = 1, escalated_at = now()`,
		"history is append-only":      `UPDATE alert_events SET note = 'x'`,
		"history is never deleted":    `DELETE FROM alert_events`,
		"resolution needs a note row": `INSERT INTO alert_events (org_id, alert_id, type, version, actor, at) SELECT org_id, id, 'resolved', 9, resolved_by, now() FROM alerts`,
	} {
		if _, err := f.pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%s: %s accepted", name, stmt)
		}
	}
	// Skipping straight from open to acknowledged without an actor breaks a CHECK.
	b := openSecondAlert(t, f)
	_, err = f.pool.Exec(ctx, `UPDATE alerts SET status = 'acknowledged', version = version + 1 WHERE id = $1`, b)
	wantConstraint(t, err, "alerts_status_fields")
}

// openSecondAlert inserts a gap alert next to the fixture's alert.
func openSecondAlert(t *testing.T, f *evalFixture) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := f.pool.QueryRow(context.Background(), `INSERT INTO alerts (org_id, shipment_id, assignment_id, device_id, rule_id, rule,
			episode_key, episode_start, episode_end, engine_version, first_evaluation_id, last_evaluation_id, opened_at, updated_at)
		SELECT org_id, shipment_id, assignment_id, device_id, 'R-GAP-3', 'data_gap', 'gap@x', $2, $2, engine_version,
			first_evaluation_id, last_evaluation_id, $2, $2 FROM alerts WHERE assignment_id = $1 LIMIT 1 RETURNING id`,
		f.assign.ID, minute(31)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAlertRelayOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	as := store.NewAlertStore(f.pool)
	a := openExcursionAlert(t, f)
	if n, err := as.Escalate(ctx, alerts.DefaultEscalation(), minute(46), 10); n != 1 || err != nil {
		t.Fatalf("escalate %d %v", n, err)
	}
	// Two alerters at once over the same outbox, writing to one mailbox:
	// each event becomes one notify job, delivered once.
	dir := filepath.Join(t.TempDir(), "mail")
	mb, err := alerts.NewMailbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	queued, delivered := make([]int, 2), make([]int, 2)
	for i := range queued {
		wg.Add(1)
		go func() {
			defer wg.Done()
			js := store.NewJobStore(f.pool)
			n, err := js.QueueOutbox(ctx, alerts.JobKindNotify, 100, 8, minute(47))
			if err != nil {
				t.Error(err)
			}
			queued[i] = n
			r, err := jobs.NewRunner(js, map[string]jobs.Handler{alerts.JobKindNotify: alerts.NewRelay(store.NewAlertStore(f.pool), mb, nil).Handler()},
				jobs.Options{Owner: fmt.Sprintf("alerter-%d", i)})
			if err != nil {
				t.Error(err)
				return
			}
			res, err := r.RunOnce(ctx, minute(47), 100)
			if err != nil {
				t.Error(err)
			}
			delivered[i] = res.Succeeded
		}()
	}
	wg.Wait()
	if queued[0]+queued[1] != 2 || delivered[0]+delivered[1] != 2 {
		t.Fatalf("queued %v delivered %v, want the opened and escalated events once", queued, delivered)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE published_at IS NULL`); n != 0 {
		t.Fatalf("%d events left", n)
	}
	if n := count(t, f.pool, `SELECT count(*) FROM jobs WHERE kind = 'notify' AND status = 'succeeded' AND attempts = 1`); n != 2 {
		t.Fatalf("%d succeeded jobs", n)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("mailbox %v", entries)
	}
	var mails []string
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		mails = append(mails, string(b))
	}
	all := strings.Join(mails, "\n----\n")
	// Opened: dispatchers only. Level 1: dispatchers and site managers.
	if strings.Count(all, "dana@nordic-pharma.example") != 2 || strings.Count(all, "sam@nordic-pharma.example") != 1 ||
		strings.Contains(all, "quinn@") || strings.Contains(all, "ari@") || strings.Contains(all, "felix@") ||
		!strings.Contains(all, "Escalated (level 1)") || !strings.Contains(all, a.ID.String()) {
		t.Fatalf("mails:\n%s", all)
	}
	// Nothing left: another pass queues nothing.
	if n, err := store.NewJobStore(f.pool).QueueOutbox(ctx, alerts.JobKindNotify, 100, 8, minute(48)); n != 0 || err != nil {
		t.Fatalf("second pass %d %v", n, err)
	}
	r, err := as.Recipients(ctx, f.nordic.ID, []auth.Role{auth.RoleAuditor})
	if err != nil || len(r) != 1 || r[0].Email != "ari@nordic-pharma.example" {
		t.Fatalf("recipients %v %v", r, err)
	}
}
