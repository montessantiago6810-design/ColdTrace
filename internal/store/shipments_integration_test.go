//go:build integration

package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

type shipFixture struct {
	pool          *pgxpool.Pool
	svc           *shipments.Service
	nordic, fresh uuid.UUID
	quinn, dana   uuid.UUID
}

func newShipFixture(t *testing.T) shipFixture {
	t.Helper()
	pool := seeded(t)
	ctx := context.Background()
	q := db.New(pool)
	nordic, _ := q.GetOrganizationBySlug(ctx, "nordic-pharma")
	fresh, _ := q.GetOrganizationBySlug(ctx, "fresh-fleet")
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	dana, _ := q.GetUserByEmail(ctx, "dana@nordic-pharma.example")
	return shipFixture{
		pool: pool, svc: shipments.NewService(store.NewShipmentStore(pool), nil),
		nordic: nordic.ID, fresh: fresh.ID, quinn: quinn.ID, dana: dana.ID,
	}
}

func i32(v int32) *int32 { return &v }

func limits(excursion int32) shipments.LimitsInput {
	return shipments.LimitsInput{
		MinCMilli: i32(2000), MaxCMilli: i32(8000), MaxExcursionMin: i32(excursion), MaxCumulativeMin: i32(120), MKTLimitCMilli: i32(8000),
	}
}

func route() []shipments.LegInput {
	return []shipments.LegInput{
		{Origin: "Oslo DC", Destination: "Gardermoen", Mode: "road", PlannedDeparture: "2026-12-08T06:00:00+01:00", PlannedArrival: "2026-12-08T07:30:00+01:00"},
		{Origin: "Gardermoen", Destination: "Madrid Hub", Mode: "air", PlannedDeparture: "2026-12-08T09:00:00+01:00", PlannedArrival: "2026-12-08T13:10:00+01:00"},
	}
}

func TestProfilesAndShipmentsOnPostgres(t *testing.T) {
	f := newShipFixture(t)
	ctx := context.Background()

	p, err := f.svc.CreateProfile(ctx, f.nordic, f.quinn, shipments.NewProfile{Code: "VAX-2-8", Name: "Vaccines", Limits: limits(30)})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if p.Profile.LatestVersion != 1 || len(p.Versions) != 1 || p.Profile.Latest.Limits.ActivationEnergyJPerMol != shipments.DefaultActivationEnergy {
		t.Fatalf("%+v", p)
	}
	if _, err := f.svc.CreateProfile(ctx, f.nordic, f.quinn, shipments.NewProfile{Code: "VAX-2-8", Name: "Again", Limits: limits(30)}); !errors.Is(err, shipments.ErrDuplicateCode) {
		t.Fatalf("duplicate code: %v", err)
	}
	// Codes are unique per organization only.
	if _, err := f.svc.CreateProfile(ctx, f.fresh, f.dana, shipments.NewProfile{Code: "VAX-2-8", Name: "Fresh", Limits: limits(30)}); err != nil {
		t.Fatalf("same code in another org: %v", err)
	}

	s1, err := f.svc.CreateShipment(ctx, f.nordic, f.dana, shipments.NewShipment{Reference: "SHP-0001", ProfileID: p.Profile.ID.String(), Legs: route()})
	if err != nil {
		t.Fatalf("CreateShipment: %v", err)
	}
	if s1.Shipment.ProfileVersion != 1 || len(s1.Legs) != 2 || len(s1.Events) != 1 || s1.Events[0].Action != shipments.ActionCreate {
		t.Fatalf("%+v", s1)
	}
	if _, err := f.svc.CreateShipment(ctx, f.fresh, f.dana, shipments.NewShipment{Reference: "SHP-0001", ProfileID: p.Profile.ID.String(), Legs: route()}); err == nil {
		t.Fatal("fresh used nordic's profile")
	}

	// Unchanged and stale versions are refused; a real change is version 2.
	if _, err := f.svc.AddProfileVersion(ctx, f.nordic, p.Profile.ID, f.quinn, shipments.NewVersion{BaseVersion: 1, Limits: limits(30), Note: "same"}); !errors.Is(err, shipments.ErrUnchanged) {
		t.Fatalf("unchanged: %v", err)
	}
	if _, err := f.svc.AddProfileVersion(ctx, f.fresh, p.Profile.ID, f.quinn, shipments.NewVersion{BaseVersion: 1, Limits: limits(15), Note: "x"}); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("cross-org version: %v", err)
	}

	// Eight editors start from version 1 at once: exactly one wins.
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.svc.AddProfileVersion(ctx, f.nordic, p.Profile.ID, f.quinn,
				shipments.NewVersion{BaseVersion: 1, Limits: limits(int32(10 + i)), Note: "tighter"})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	won, stale := 0, 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, shipments.ErrStaleVersion):
			stale++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if won != 1 || stale != 7 {
		t.Fatalf("won=%d stale=%d", won, stale)
	}
	pd, err := f.svc.GetProfile(ctx, f.nordic, p.Profile.ID)
	if err != nil || pd.Profile.LatestVersion != 2 || len(pd.Versions) != 2 || pd.Versions[0].Version != 2 {
		t.Fatalf("after race: %+v, %v", pd, err)
	}

	// The first shipment keeps version 1; a new one pins version 2.
	got, err := f.svc.GetShipment(ctx, f.nordic, s1.Shipment.ID)
	if err != nil || got.Profile.Version.Version != 1 || got.Profile.LatestVersion != 2 || got.Profile.Version.Limits.MaxExcursionMin != 30 {
		t.Fatalf("snapshot: %+v, %v", got.Profile, err)
	}
	s2, err := f.svc.CreateShipment(ctx, f.nordic, f.dana, shipments.NewShipment{Reference: "SHP-0002", ProfileID: p.Profile.ID.String(), Legs: route()})
	if err != nil || s2.Shipment.ProfileVersion != 2 {
		t.Fatalf("second shipment: %+v, %v", s2.Shipment, err)
	}
	if _, err := f.svc.CreateShipment(ctx, f.nordic, f.dana, shipments.NewShipment{Reference: "SHP-0002", ProfileID: p.Profile.ID.String(), Legs: route()}); !errors.Is(err, shipments.ErrDuplicateRef) {
		t.Fatalf("duplicate reference: %v", err)
	}
	if _, err := f.svc.GetShipment(ctx, f.fresh, s1.Shipment.ID); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("cross-org get: %v", err)
	}

	// Lifecycle with concurrent starts from the same version.
	results = make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.svc.Transition(ctx, f.nordic, s1.Shipment.ID, f.dana, shipments.ActionStart, shipments.TransitionInput{Version: 1})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	won, stale = 0, 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, shipments.ErrStaleVersion):
			stale++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if won != 1 || stale != 7 {
		t.Fatalf("starts won=%d stale=%d", won, stale)
	}
	if _, err := f.svc.Transition(ctx, f.nordic, s1.Shipment.ID, f.dana, shipments.ActionClose, shipments.TransitionInput{Version: 2}); !errors.Is(err, shipments.ErrInvalidTransition) {
		t.Fatalf("skip to close: %v", err)
	}
	if _, err := f.svc.Transition(ctx, f.fresh, s1.Shipment.ID, f.dana, shipments.ActionDeliver, shipments.TransitionInput{Version: 2}); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("cross-org transition: %v", err)
	}
	if _, err := f.svc.Transition(ctx, f.nordic, s1.Shipment.ID, f.dana, shipments.ActionDeliver, shipments.TransitionInput{Version: 2}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	done, err := f.svc.Transition(ctx, f.nordic, s1.Shipment.ID, f.quinn, shipments.ActionClose, shipments.TransitionInput{Version: 3, Reason: "reviewed"})
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	sh := done.Shipment
	if sh.Status != shipments.StatusClosed || sh.Version != 4 || sh.ActualStart == nil || sh.ActualEnd == nil || sh.ClosedAt == nil ||
		sh.ActualEnd.Before(*sh.ActualStart) || sh.ClosedAt.Before(*sh.ActualEnd) || len(done.Events) != 4 || done.Events[3].Reason != "reviewed" {
		t.Fatalf("closed: %+v events %+v", sh, done.Events)
	}

	if _, err := f.svc.Transition(ctx, f.nordic, s2.Shipment.ID, f.dana, shipments.ActionCancel, shipments.TransitionInput{Version: 1, Reason: "Order withdrawn"}); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	// Keyset paging and status filter.
	for i := range 3 {
		if _, err := f.svc.CreateShipment(ctx, f.nordic, f.dana, shipments.NewShipment{
			Reference: "SHP-1" + string(rune('0'+i)), ProfileID: p.Profile.ID.String(), Legs: route(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	var all []shipments.Shipment
	var after *shipments.Cursor
	for {
		page, err := f.svc.ListShipments(ctx, shipments.ListFilter{OrgID: f.nordic, Limit: 2, After: after})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if len(page) < 2 {
			break
		}
		last := page[len(page)-1]
		after = &shipments.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	if len(all) != 5 || all[0].Reference != "SHP-12" || all[4].Reference != "SHP-0001" {
		refs := []string{}
		for _, s := range all {
			refs = append(refs, s.Reference)
		}
		t.Fatalf("paged %v", refs)
	}
	planned, _ := f.svc.ListShipments(ctx, shipments.ListFilter{OrgID: f.nordic, Status: shipments.StatusPlanned})
	freshList, _ := f.svc.ListShipments(ctx, shipments.ListFilter{OrgID: f.fresh})
	if len(planned) != 3 || len(freshList) != 0 {
		t.Fatalf("planned %d, fresh %d", len(planned), len(freshList))
	}
}

// TestShipmentGuards checks that the database refuses what the service
// never does: skipped steps, rewritten history and moved snapshots.
func TestShipmentGuards(t *testing.T) {
	f := newShipFixture(t)
	ctx := context.Background()
	p, err := f.svc.CreateProfile(ctx, f.nordic, f.quinn, shipments.NewProfile{Code: "VAX", Name: "Vaccines", Limits: limits(30)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddProfileVersion(ctx, f.nordic, p.Profile.ID, f.quinn, shipments.NewVersion{BaseVersion: 1, Limits: limits(15), Note: "tighter"}); err != nil {
		t.Fatal(err)
	}
	s, err := f.svc.CreateShipment(ctx, f.nordic, f.dana, shipments.NewShipment{Reference: "SHP-1", ProfileID: p.Profile.ID.String(), Legs: route()})
	if err != nil {
		t.Fatal(err)
	}
	id := s.Shipment.ID
	exec := func(sql string, args ...any) error {
		_, err := f.pool.Exec(ctx, sql, args...)
		return err
	}

	// Planned: repinning is allowed by the trigger (no API uses it yet).
	if err := exec("UPDATE shipments SET profile_version = 1, version = version + 1 WHERE id = $1", id); err != nil {
		t.Fatalf("repin while planned: %v", err)
	}
	wantConstraint(t, exec("UPDATE shipments SET status = 'delivered', actual_start = now(), actual_end = now(), version = version + 1 WHERE id = $1", id), "")
	wantConstraint(t, exec("UPDATE shipments SET status = 'in_transit', version = version + 1 WHERE id = $1", id), "shipments_status_timestamps")
	wantConstraint(t, exec("UPDATE shipments SET status = 'in_transit', actual_start = now(), version = version + 5 WHERE id = $1", id), "")
	wantConstraint(t, exec("UPDATE shipments SET reference = 'SHP-X', version = version + 1 WHERE id = $1", id), "")
	wantConstraint(t, exec("UPDATE shipments SET org_id = $2, version = version + 1 WHERE id = $1", id, f.fresh), "")
	wantConstraint(t, exec("DELETE FROM shipments WHERE id = $1", id), "")
	wantConstraint(t, exec("UPDATE shipment_legs SET origin = 'Bergen' WHERE shipment_id = $1", id), "")
	wantConstraint(t, exec("DELETE FROM shipment_events WHERE shipment_id = $1", id), "")
	wantConstraint(t, exec("UPDATE product_profile_versions SET max_c_milli = 25000 WHERE profile_id = $1", p.Profile.ID), "")
	wantConstraint(t, exec("DELETE FROM product_profile_versions WHERE profile_id = $1", p.Profile.ID), "")
	wantConstraint(t, exec("UPDATE product_profiles SET latest_version = 5 WHERE id = $1", p.Profile.ID), "")
	wantConstraint(t, exec("UPDATE product_profiles SET code = 'OTHER' WHERE id = $1", p.Profile.ID), "")

	// Once in transit the pinned version is fixed.
	cur, _ := f.svc.GetShipment(ctx, f.nordic, id)
	if _, err := f.svc.Transition(ctx, f.nordic, id, f.dana, shipments.ActionStart, shipments.TransitionInput{Version: cur.Shipment.Version}); err != nil {
		t.Fatal(err)
	}
	wantConstraint(t, exec("UPDATE shipments SET profile_version = 2, version = version + 1 WHERE id = $1", id), "")

	// A shipment cannot point at another organization's profile, and a
	// version must belong to its profile's organization.
	wantConstraint(t, exec(`INSERT INTO shipments (org_id, reference, profile_id, profile_version, planned_start, planned_end, created_by)
		VALUES ($1, 'SHP-F', $2, 1, now(), now() + interval '1 hour', $3)`, f.fresh, p.Profile.ID, f.dana), "shipments_profile_version_fk")
	wantConstraint(t, exec(`INSERT INTO product_profile_versions (profile_id, version, org_id, min_c_milli, max_c_milli, max_excursion_min, max_cumulative_min, created_by)
		VALUES ($1, 3, $2, 0, 1, 0, 0, $3)`, p.Profile.ID, f.fresh, f.quinn), "product_profile_versions_profile_fk")
	// Limits that the service refuses are refused by the database too.
	wantConstraint(t, exec(`INSERT INTO product_profile_versions (profile_id, version, org_id, min_c_milli, max_c_milli, max_excursion_min, max_cumulative_min, created_by)
		VALUES ($1, 3, $2, 8000, 2000, 0, 0, $3)`, p.Profile.ID, f.nordic, f.quinn), "product_profile_versions_range")
	wantConstraint(t, exec(`INSERT INTO product_profile_versions (profile_id, version, org_id, min_c_milli, max_c_milli, max_excursion_min, max_cumulative_min, created_by)
		VALUES ($1, 3, $2, 2000, 8000, 60, 30, $3)`, p.Profile.ID, f.nordic, f.quinn), "product_profile_versions_durations")
	wantConstraint(t, exec(`INSERT INTO product_profile_versions (profile_id, version, org_id, min_c_milli, max_c_milli, max_excursion_min, max_cumulative_min, mkt_limit_c_milli, created_by)
		VALUES ($1, 3, $2, 2000, 8000, 0, 0, 9000, $3)`, p.Profile.ID, f.nordic, f.quinn), "product_profile_versions_mkt_limit")

	// The event log still tells the whole story.
	final, err := f.svc.GetShipment(ctx, f.nordic, id)
	if err != nil {
		t.Fatal(err)
	}
	if final.Shipment.Status != shipments.StatusInTransit || len(final.Events) != 2 || final.Events[1].Action != shipments.ActionStart {
		t.Fatalf("%+v %+v", final.Shipment, final.Events)
	}
}
