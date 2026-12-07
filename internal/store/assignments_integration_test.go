//go:build integration

package store_test

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// TestDeviceAssignmentsOnPostgres runs the assignment rules against the
// real schema: the exclusion constraint, concurrent bookings, the guard
// trigger, delivery/cancel closing periods and the readings queries.
func TestDeviceAssignmentsOnPostgres(t *testing.T) {
	f := readingSetup(t)
	ctx := context.Background()
	q := db.New(f.pool)
	quinn, _ := q.GetUserByEmail(ctx, "quinn@nordic-pharma.example")
	dana, _ := q.GetUserByEmail(ctx, "dana@nordic-pharma.example")
	org := f.nordic.ID
	clock := t0
	svc := shipments.NewService(store.NewShipmentStore(f.pool), func() time.Time { return clock })
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }

	p, err := svc.CreateProfile(ctx, org, quinn.ID, shipments.NewProfile{Code: "VAX", Name: "Vaccines", Limits: limits(30)})
	if err != nil {
		t.Fatal(err)
	}
	ship := func(ref string) shipments.Detail {
		d, err := svc.CreateShipment(ctx, org, dana.ID, shipments.NewShipment{Reference: ref, ProfileID: p.Profile.ID.String(), Legs: route()})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	a, b := ship("A-1"), ship("B-1")
	assign := func(s shipments.Detail, dev uuid.UUID, from, to string) (shipments.Assignment, error) {
		return svc.Assign(ctx, org, s.Shipment.ID, dana.ID, shipments.NewAssignment{DeviceID: dev.String(), From: from, To: to})
	}

	first, err := assign(a, f.sensor.ID, at(0), at(2*time.Hour))
	if err != nil || first.DeviceSerial != "RD-0001" || first.ShipmentReference != "A-1" || !first.From.Equal(t0) || !first.To.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("%+v %v", first, err)
	}
	_, err = assign(b, f.sensor.ID, at(time.Hour), "")
	var ov *shipments.OverlapError
	if !errors.As(err, &ov) || len(ov.Conflicts) != 1 || ov.Conflicts[0].ID != first.ID {
		t.Fatalf("overlap: %v", err)
	}
	backToBack, err := assign(b, f.sensor.ID, at(2*time.Hour), at(3*time.Hour))
	if err != nil {
		t.Fatalf("back to back: %v", err)
	}
	for name, dev := range map[string]uuid.UUID{"revoked": f.gone.ID, "other org": f.other.ID} {
		var v *shipments.ValidationError
		if _, err := assign(a, dev, "", ""); !errors.As(err, &v) || v.Fields["deviceId"] == "" {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The database refuses an overlap even without the service.
	exec := func(sql string, args ...any) error {
		_, err := f.pool.Exec(ctx, sql, args...)
		return err
	}
	wantConstraint(t, exec(`INSERT INTO device_assignments (org_id, shipment_id, device_id, valid_during, created_at, created_by)
		VALUES ($1, $2, $3, tstzrange($4, NULL, '[)'), now(), $5)`, org, b.Shipment.ID, f.sensor.ID, t0.Add(30*time.Minute), dana.ID),
		"device_assignments_no_overlap")
	wantConstraint(t, exec(`INSERT INTO device_assignments (org_id, shipment_id, device_id, valid_during, created_at, created_by)
		VALUES ($1, $2, $3, tstzrange($4, $4, '[)'), now(), $5)`, org, b.Shipment.ID, f.sensor.ID, t0.Add(9*time.Hour), dana.ID),
		"device_assignments_period_shape")
	wantConstraint(t, exec(`INSERT INTO device_assignments (org_id, shipment_id, device_id, valid_during, created_at, created_by)
		VALUES ($1, $2, $3, tstzrange($4, $4::timestamptz + interval '1 hour', '[]'), now(), $5)`, org, b.Shipment.ID, f.sensor.ID, t0.Add(9*time.Hour), dana.ID),
		"device_assignments_period_shape")
	wantConstraint(t, exec(`INSERT INTO device_assignments (org_id, shipment_id, device_id, valid_during, created_at, created_by)
		VALUES ($1, $2, $3, tstzrange($4, NULL, '[)'), now(), $5)`, f.fresh.ID, b.Shipment.ID, f.other.ID, t0.Add(9*time.Hour), dana.ID),
		"device_assignments_shipment_fk")
	wantConstraint(t, exec(`INSERT INTO device_assignments (org_id, shipment_id, device_id, valid_during, created_at, created_by)
		VALUES ($1, $2, $3, tstzrange($4, NULL, '[)'), now(), $5)`, org, b.Shipment.ID, f.other.ID, t0.Add(9*time.Hour), dana.ID),
		"device_assignments_device_fk")

	// Guard trigger: identity fixed, end only earlier, nothing deleted.
	wantConstraint(t, exec(`UPDATE device_assignments SET device_id = $2 WHERE id = $1`, first.ID, f.gone.ID), "")
	wantConstraint(t, exec(`UPDATE device_assignments SET shipment_id = $2 WHERE id = $1`, first.ID, b.Shipment.ID), "")
	wantConstraint(t, exec(`UPDATE device_assignments SET valid_during = tstzrange($2, upper(valid_during), '[)') WHERE id = $1`, first.ID, t0.Add(-time.Hour)), "")
	wantConstraint(t, exec(`UPDATE device_assignments SET valid_during = tstzrange(lower(valid_during), NULL, '[)') WHERE id = $1`, first.ID), "")
	wantConstraint(t, exec(`UPDATE device_assignments SET valid_during = tstzrange(lower(valid_during), $2, '[)') WHERE id = $1`, first.ID, t0.Add(150*time.Minute)), "")
	wantConstraint(t, exec(`DELETE FROM device_assignments WHERE id = $1`, first.ID), "")

	// Eight dispatchers book the same free day at once: exactly one wins,
	// the others are told who has it.
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, overlaps := 0, 0
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := a
			if i%2 == 1 {
				s = b
			}
			_, err := assign(s, f.sensor.ID, at(48*time.Hour), at(72*time.Hour))
			var ov *shipments.OverlapError
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.As(err, &ov) && len(ov.Conflicts) == 1:
				overlaps++
			default:
				t.Errorf("concurrent assign: %v", err)
			}
		}()
	}
	wg.Wait()
	if wins != 1 || overlaps != 7 {
		t.Fatalf("wins %d, overlaps %d", wins, overlaps)
	}

	// Readings every minute for three hours, plus another org's device.
	var batch []ingest.Reading
	for seq := int64(0); seq < 180; seq++ {
		batch = append(batch, rd(f.sensor, seq, 4000+int32(seq%7)*100))
	}
	batch = append(batch, rd(f.other, 1, 9000))
	if _, err := store.NewReadingStore(f.pool).WriteBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(4 * time.Hour)
	readings := func(s shipments.Detail, res string) shipments.ShipmentReadings {
		t.Helper()
		r, err := svc.Readings(ctx, org, s.Shipment.ID, shipments.ReadingsQuery{Resolution: res, From: at(0), To: at(4 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	raw := readings(a, "raw")
	if len(raw.Series) != 1 || len(raw.Series[0].Points) != 120 || raw.Series[0].DeviceSerial != "RD-0001" {
		t.Fatalf("raw A: %+v", raw.Series)
	}
	if pt := raw.Series[0].Points[3]; !pt.At.Equal(t0.Add(3*time.Minute)) || pt.MinMilli != 4300 || pt.N != 1 || pt.DoorOpen != 0 {
		t.Fatalf("raw point: %+v", pt)
	}
	if got := len(readings(b, "raw").Series[0].Points); got != 60 {
		t.Fatalf("raw B: %d", got)
	}
	agg := readings(a, "15m")
	if len(agg.Series[0].Points) != 8 {
		t.Fatalf("15m A: %+v", agg.Series)
	}
	for i, pt := range agg.Series[0].Points {
		var sum, lo, hi, doors int32 = 0, math.MaxInt32, math.MinInt32, 0
		for seq := i * 15; seq < i*15+15; seq++ {
			v := 4000 + int32(seq%7)*100
			sum, lo, hi = sum+v, min(lo, v), max(hi, v)
			if seq%2 == 0 {
				doors++
			}
		}
		avg := int32(math.Round(float64(sum) / 15))
		if !pt.At.Equal(t0.Add(time.Duration(i)*15*time.Minute)) || pt.N != 15 || pt.MinMilli != lo || pt.MaxMilli != hi || pt.AvgMilli != avg || pt.DoorOpen != doors {
			t.Fatalf("bucket %d = %+v, want min %d max %d avg %d doors %d", i, pt, lo, hi, avg, doors)
		}
	}

	// Deliver A at 01:30: its period ends there and later readings drop
	// out. Cancel B: its later periods are withdrawn.
	clock = t0
	started, err := svc.Transition(ctx, org, a.Shipment.ID, dana.ID, shipments.ActionStart, shipments.TransitionInput{Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(90 * time.Minute)
	delivered, err := svc.Transition(ctx, org, a.Shipment.ID, dana.ID, shipments.ActionDeliver, shipments.TransitionInput{Version: started.Shipment.Version})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range delivered.Assignments {
		switch {
		case x.ID == first.ID && (x.To == nil || !x.To.Equal(clock) || x.EndedAt == nil || x.Status != shipments.AssignmentActive):
			t.Fatalf("first after delivery: %+v", x)
		case x.ID != first.ID && x.Status != shipments.AssignmentWithdrawn:
			t.Fatalf("future assignment after delivery: %+v", x)
		}
	}
	if got := len(readings(a, "raw").Series[0].Points); got != 90 {
		t.Fatalf("raw A after delivery: %d", got)
	}
	if _, err := assign(a, f.sensor.ID, at(100*time.Minute), ""); !errors.Is(err, shipments.ErrNotAssignable) {
		t.Fatalf("assign to delivered: %v", err)
	}
	canceled, err := svc.Transition(ctx, org, b.Shipment.ID, dana.ID, shipments.ActionCancel, shipments.TransitionInput{Version: 1, Reason: "order withdrawn"})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range canceled.Assignments {
		if x.Status != shipments.AssignmentWithdrawn {
			t.Fatalf("B after cancel: %+v", x)
		}
	}
	// Withdrawn rows are final and no longer block the device.
	wantConstraint(t, exec(`UPDATE device_assignments SET status = 'active' WHERE id = $1`, backToBack.ID), "")
	c := ship("C-1")
	if _, err := assign(c, f.sensor.ID, at(2*time.Hour), ""); err != nil {
		t.Fatalf("after release: %v", err)
	}
	if _, err := svc.EndAssignment(ctx, org, a.Shipment.ID, first.ID, dana.ID); !errors.Is(err, shipments.ErrAssignmentEnded) {
		t.Fatalf("end ended: %v", err)
	}
	if _, err := svc.EndAssignment(ctx, f.fresh.ID, a.Shipment.ID, first.ID, dana.ID); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("end from other org: %v", err)
	}
}
