//go:build integration

package store_test

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/board"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// waitNotice returns the next notice of kind on sub within 5 s.
func waitNotice(t *testing.T, sub *live.Subscription, kind live.Kind, id uuid.UUID) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-sub.Ready():
			for _, n := range sub.Drain() {
				if n.Kind == kind && (id == uuid.Nil || n.ID == id) {
					return
				}
			}
		case <-deadline:
			t.Fatalf("no %s notice for %s", kind, id)
		}
	}
}

// startListener runs a LiveListener and waits until it receives a probe.
func startListener(t *testing.T, f *evalFixture) (*live.Hub, *live.Subscription) {
	t.Helper()
	hub := live.NewHub(0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = store.NewLiveListener(f.pool, hub, nil).Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	sub := hub.Subscribe(f.nordic.ID)
	t.Cleanup(sub.Close)
	probe := uuid.New()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := f.pool.Exec(context.Background(), `SELECT pg_notify($1, json_build_object('org', $2::uuid, 'kind', 'case', 'id', $3::uuid)::text)`,
			store.LiveChannel, f.nordic.ID, probe); err != nil {
			t.Fatal(err)
		}
		select {
		case <-sub.Ready():
			for _, n := range sub.Drain() {
				if n.ID == probe {
					return hub, sub
				}
			}
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("listener never received the probe")
		}
	}
}

func TestCasesOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	_, sub := startListener(t, f)

	// The evaluator opening an alert and a shipment change both notify.
	alert := openExcursionAlert(t, f)
	waitNotice(t, sub, live.KindAlert, alert.ID)

	// A reading received after the case is opened stays out of its snapshot.
	f.write(t, evalReading(f.sensor, 26, 26, 5000, 40))

	clock := minute(31)
	svc := cases.NewService(store.NewCaseStore(f.pool), func() time.Time { return clock })
	d, err := svc.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, AlertID: &alert.ID, Title: "Excursion EV-1", Note: "Check the reefer log"})
	if err != nil {
		t.Fatal(err)
	}
	waitNotice(t, sub, live.KindCase, d.ID)
	if !d.Verified || d.Number != 1 || d.Reference() != "CASE-000001" || d.Readings != 26 || d.CreatedByName == "" ||
		d.ShipmentReference != "EV-1" || d.SnapshotBytes != len(d.Snapshot) {
		t.Fatalf("case %+v verified=%v", d.Case, d.Verified)
	}
	snap := d.Decoded
	if len(snap.Assignments) != 1 || snap.Assignments[0].Evaluation == nil || len(snap.Alerts) != 1 || snap.Alerts[0].ID != alert.ID ||
		snap.Profile.MaxCMilli != 8000 || snap.Profile.Version != 1 || snap.Shipment.Status != "in_transit" ||
		!snap.CapturedAt.Equal(clock) || snap.Reference != d.Reference() {
		t.Fatalf("snapshot %+v", snap)
	}
	ev := snap.Assignments[0].Evaluation
	if ev.ID <= 0 || ev.GapThresholdMin <= 0 || len(ev.Result.Episodes) == 0 || ev.Result.EngineVersion == "" {
		t.Fatalf("evaluation %+v", ev)
	}
	rs := snap.Assignments[0].Readings
	if rs[0].Seq != 0 || rs[len(rs)-1].Seq != 25 || rs[10].TempCMilli != 8500 {
		t.Fatalf("readings %+v … %+v", rs[0], rs[len(rs)-1])
	}
	if n := count(t, f.pool, `SELECT count(*) FROM outbox_events WHERE type = 'case.opened' AND aggregate_id = $1
		AND payload->>'snapshotSha256' = $2`, d.ID, d.SnapshotSHA256); n != 1 {
		t.Fatalf("case.opened outbox events = %d", n)
	}

	// Reading it back gives the same verified bytes.
	again, err := svc.Get(ctx, f.nordic.ID, d.ID)
	if err != nil || !again.Verified || string(again.Snapshot) != string(d.Snapshot) {
		t.Fatalf("get: verified=%v err=%v", again.Verified, err)
	}

	var exists *cases.ExistsError
	if _, err := svc.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, AlertID: &alert.ID, Title: "again"}); !errors.As(err, &exists) || exists.CaseID != d.ID {
		t.Fatalf("second case for the alert: %v", err)
	}
	if _, err := svc.Create(ctx, f.fresh.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, Title: "x"}); !errors.Is(err, cases.ErrShipmentNotFound) {
		t.Fatalf("other org's shipment: %v", err)
	}
	stranger := uuid.New()
	if _, err := svc.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, AlertID: &stranger, Title: "x"}); !errors.Is(err, cases.ErrAlertNotFound) {
		t.Fatalf("unknown alert: %v", err)
	}

	// Cases opened at the same moment get distinct, consecutive numbers.
	var wg sync.WaitGroup
	numbers := make([]int, 6)
	for i := range numbers {
		wg.Go(func() {
			c, err := svc.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, Title: "parallel"})
			if err != nil || !c.Verified {
				t.Errorf("parallel create: %v", err)
				return
			}
			numbers[i] = int(c.Number)
		})
	}
	wg.Wait()
	sort.Ints(numbers)
	for i, n := range numbers {
		if n != i+2 {
			t.Fatalf("numbers %v", numbers)
		}
	}
	list, err := svc.List(ctx, cases.ListFilter{OrgID: f.nordic.ID, ShipmentID: &f.ship.Shipment.ID, Limit: 3})
	if err != nil || len(list) != 3 {
		t.Fatalf("list %d %v", len(list), err)
	}
	if other, _ := svc.List(ctx, cases.ListFilter{OrgID: f.fresh.ID, Limit: 50}); len(other) != 0 {
		t.Fatalf("fresh sees %d nordic cases", len(other))
	}

	// The database refuses changes, deletions and mismatched hashes.
	_, err = f.pool.Exec(ctx, `UPDATE cases SET title = 'edited' WHERE id = $1`, d.ID)
	wantConstraint(t, err, "")
	_, err = f.pool.Exec(ctx, `DELETE FROM cases WHERE id = $1`, d.ID)
	wantConstraint(t, err, "")
	insert := `INSERT INTO cases (id, org_id, number, shipment_id, title, snapshot_format, snapshot, snapshot_sha256, readings, created_by, created_at)
		VALUES ($1, $2, 99, $3, 'manual', 'coldtrace-case-snapshot/1', $4, $5, 0, $6, now())`
	_, err = f.pool.Exec(ctx, insert, uuid.New(), f.nordic.ID, f.ship.Shipment.ID, []byte(`{"format":"x"}`), cases.Digest([]byte("other")), quinn.ID)
	wantConstraint(t, err, "cases_snapshot_sha256")
	// A shipment of another organization, or an alert of another shipment.
	_, err = f.pool.Exec(ctx, insert, uuid.New(), f.fresh.ID, f.ship.Shipment.ID, []byte("{}"), cases.Digest([]byte("{}")), quinn.ID)
	wantConstraint(t, err, "cases_shipment_fk")
	_, err = f.pool.Exec(ctx, `INSERT INTO cases (id, org_id, number, shipment_id, alert_id, title, snapshot_format, snapshot, snapshot_sha256, readings, created_by, created_at)
		VALUES ($1, $2, 97, $3, $4, 'x', 'coldtrace-case-snapshot/1', '{}', $5, 0, $6, now())`,
		uuid.New(), f.nordic.ID, f.ship.Shipment.ID, uuid.New(), cases.Digest([]byte("{}")), quinn.ID)
	wantConstraint(t, err, "cases_alert_fk")

	// Bytes written behind the application's back with a matching hash but
	// not in canonical form are not trusted.
	rewritten := []byte(" " + string(d.Snapshot))
	forged := uuid.New()
	if _, err := f.pool.Exec(ctx, insert, forged, f.nordic.ID, f.ship.Shipment.ID, rewritten, cases.Digest(rewritten), quinn.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Get(ctx, f.nordic.ID, forged); err != nil || got.Verified {
		t.Fatalf("forged snapshot verified=%v err=%v", got.Verified, err)
	}
}

func TestBoardRowsOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	bs := store.NewBoardStore(f.pool)

	rows, truncated, err := bs.Rows(ctx, f.nordic.ID, minute(5))
	if err != nil || truncated || len(rows) != 1 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	if r := rows[0]; r.Reference != "EV-1" || r.Status != "in_transit" || r.ActiveSensors != 1 || r.LastReadingAt != nil || r.ProfileCode != "VAX" {
		t.Fatalf("before readings %+v", r)
	}

	alert := openExcursionAlert(t, f)
	// A reading measured after "now" is not the newest reading yet.
	f.write(t, ingest.Reading{OrgID: f.sensor.OrgID, DeviceID: f.sensor.ID, Seq: 99, MeasuredAt: minute(90), ReceivedAt: minute(90),
		TempCMilli: 4000, Source: ingest.SourceMQTT})
	rows, _, err = bs.Rows(ctx, f.nordic.ID, minute(31))
	if err != nil {
		t.Fatal(err)
	}
	r := rows[0]
	if r.OpenAlerts != 1 || r.AcknowledgedAlerts != 0 || r.OldestOpenAlertAt == nil || r.LastReadingAt == nil ||
		!r.LastReadingAt.Equal(minute(25)) || *r.LastTempCMilli != 5000 {
		t.Fatalf("with alert %+v", r)
	}
	e := board.DefaultPolicy.Classify(r, minute(31))
	if e.Tier != board.TierOpenAlert || e.Freshness != board.FreshnessDelayed {
		t.Fatalf("classified %+v", e)
	}

	// Other organizations see nothing of it.
	if rows, _, _ := bs.Rows(ctx, f.fresh.ID, minute(31)); len(rows) != 0 {
		t.Fatalf("fresh board %+v", rows)
	}

	// Delivered shipments stay on the board, closed ones leave it, and a
	// case shows on the card.
	quinn, _ := db.New(f.pool).GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	if _, err := cases.NewService(store.NewCaseStore(f.pool), func() time.Time { return minute(95) }).Create(ctx, f.nordic.ID, quinn.ID,
		cases.NewCase{ShipmentID: f.ship.Shipment.ID, AlertID: &alert.ID, Title: "x"}); err != nil {
		t.Fatal(err)
	}
	f.ship = f.transition(t, 100, shipments.ActionDeliver, f.ship)
	rows, _, _ = bs.Rows(ctx, f.nordic.ID, minute(101))
	if len(rows) != 1 || rows[0].Status != "delivered" || rows[0].ActiveSensors != 0 || rows[0].Cases != 1 {
		t.Fatalf("delivered %+v", rows)
	}
}
