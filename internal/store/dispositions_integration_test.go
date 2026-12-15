//go:build integration

package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

func TestDispositionsOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	clock := minute(31)
	cs := store.NewCaseStore(f.pool)
	svc := cases.NewService(cs, func() time.Time { return clock }).WithDispositions(cs)
	c, err := svc.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, Title: "Door event"})
	if err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context) error { return nil }

	// Eight reviewers decide at once: one record.
	var wg sync.WaitGroup
	var mu sync.Mutex
	var won []cases.Disposition
	errs := map[error]int{}
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dec := []cases.Decision{cases.DecisionRelease, cases.DecisionQuarantine}[i%2]
			d, err := svc.Dispose(ctx, f.nordic.ID, quinn.ID, c.ID, cases.NewDisposition{Decision: dec, Rationale: "Reviewed.", SnapshotSHA256: c.SnapshotSHA256}, ok)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				won = append(won, d)
				return
			}
			errs[err]++
		}()
	}
	wg.Wait()
	if len(won) != 1 || errs[cases.ErrDispositionExists] != 7 {
		t.Fatalf("winners %d, errors %v", len(won), errs)
	}
	got, err := svc.Disposition(ctx, f.nordic.ID, c.ID)
	if err != nil || got.ID != won[0].ID || !got.Intact() || got.DecidedByName == "" {
		t.Fatalf("read back %+v, %v (intact %v)", got, err, got.Intact())
	}
	if _, err := svc.Disposition(ctx, f.fresh.ID, c.ID); !errors.Is(err, cases.ErrNotFound) {
		t.Fatalf("other org: %v", err)
	}

	// The table refuses edits, deletes, foreign snapshots and stale step-ups.
	for name, sql := range map[string]string{
		"update": `UPDATE case_dispositions SET decision = 'reject' WHERE case_id = $1`,
		"delete": `DELETE FROM case_dispositions WHERE case_id = $1`,
	} {
		if _, err := f.pool.Exec(ctx, sql, c.ID); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c2, err := svc.Create(ctx, f.nordic.ID, quinn.ID, cases.NewCase{ShipmentID: f.ship.Shipment.ID, Title: "Second look"})
	if err != nil {
		t.Fatal(err)
	}
	base := cases.Disposition{ID: uuid.New(), OrgID: f.nordic.ID, CaseID: c2.ID, Decision: cases.DecisionReject, Rationale: "x",
		SnapshotSHA256: c2.SnapshotSHA256, ReauthenticatedAt: clock, DecidedBy: quinn.ID, DecidedAt: clock, RecordSHA256: c2.SnapshotSHA256}
	for name, edit := range map[string]func(*cases.Disposition){
		"other case's snapshot": func(d *cases.Disposition) { d.SnapshotSHA256 = c.SnapshotSHA256 },
		"other org":             func(d *cases.Disposition) { d.OrgID = f.fresh.ID },
		"stale step-up":         func(d *cases.Disposition) { d.ReauthenticatedAt = clock.Add(-6 * time.Minute) },
		"step-up after":         func(d *cases.Disposition) { d.ReauthenticatedAt = clock.Add(time.Second) },
		"unknown decision":      func(d *cases.Disposition) { d.Decision = "destroy" },
		"padded rationale":      func(d *cases.Disposition) { d.Rationale = " x " },
		"bad record hash":       func(d *cases.Disposition) { d.RecordSHA256 = "nope" },
	} {
		d := base
		edit(&d)
		if _, err := cs.InsertDisposition(ctx, d); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := cs.InsertDisposition(ctx, base); err != nil {
		t.Fatalf("valid row refused: %v", err)
	}
}
