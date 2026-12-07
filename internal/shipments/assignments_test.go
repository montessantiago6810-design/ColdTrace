package shipments_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments/shipmentstest"
)

func i32(v int32) *int32 { return &v }

// fixture is a service on the in-memory store with a movable clock, one
// profile, two shipments and two sensors.
type fixture struct {
	t        *testing.T
	ctx      context.Context
	clock    time.Time
	store    *shipmentstest.Store
	svc      *shipments.Service
	org, by  uuid.UUID
	a, b     shipments.Detail
	s1, s2   uuid.UUID
	gw       uuid.UUID
	other    uuid.UUID // sensor of another organization
	revoked  uuid.UUID
	otherOrg uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), clock: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
		store: shipmentstest.NewStore(), org: uuid.New(), by: uuid.New(), otherOrg: uuid.New()}
	f.svc = shipments.NewService(f.store, func() time.Time { return f.clock })
	p, err := f.svc.CreateProfile(f.ctx, f.org, f.by, shipments.NewProfile{
		Code: "VAX", Name: "Vaccines", Limits: shipments.LimitsInput{
			MinCMilli: i32(2000), MaxCMilli: i32(8000), MaxExcursionMin: i32(30), MaxCumulativeMin: i32(120),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.a = f.ship("A-1", p.Profile.ID)
	f.b = f.ship("B-1", p.Profile.ID)
	f.s1 = f.store.AddDevice(shipmentstest.Device{OrgID: f.org, Serial: "S-1", Name: "Pallet 1", Sensor: true})
	f.s2 = f.store.AddDevice(shipmentstest.Device{OrgID: f.org, Serial: "S-2", Name: "Pallet 2", Sensor: true})
	f.gw = f.store.AddDevice(shipmentstest.Device{OrgID: f.org, Serial: "GW-1", Name: "Truck gateway"})
	f.revoked = f.store.AddDevice(shipmentstest.Device{OrgID: f.org, Serial: "S-9", Name: "Old", Sensor: true, Revoked: true})
	f.other = f.store.AddDevice(shipmentstest.Device{OrgID: f.otherOrg, Serial: "S-1", Name: "Theirs", Sensor: true})
	return f
}

func (f *fixture) ship(ref string, profileID uuid.UUID) shipments.Detail {
	f.t.Helper()
	d, err := f.svc.CreateShipment(f.ctx, f.org, f.by, shipments.NewShipment{
		Reference: ref, ProfileID: profileID.String(), Legs: []shipments.LegInput{{
			Origin: "Oslo DC", Destination: "Madrid Hub", Mode: "road",
			PlannedDeparture: "2026-12-08T06:00:00Z", PlannedArrival: "2026-12-10T06:00:00Z",
		}},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *fixture) at(h, m int) string {
	return f.clock.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).Format(time.RFC3339)
}

func (f *fixture) assign(shipmentID, device uuid.UUID, from, to string) (shipments.Assignment, error) {
	return f.svc.Assign(f.ctx, f.org, shipmentID, f.by, shipments.NewAssignment{DeviceID: device.String(), From: from, To: to})
}

func (f *fixture) mustAssign(shipmentID, device uuid.UUID, from, to string) shipments.Assignment {
	f.t.Helper()
	a, err := f.assign(shipmentID, device, from, to)
	if err != nil {
		f.t.Fatalf("assign %s..%s: %v", from, to, err)
	}
	return a
}

func fieldErr(t *testing.T, err error, field string) {
	t.Helper()
	var v *shipments.ValidationError
	if !errors.As(err, &v) || v.Fields[field] == "" {
		t.Fatalf("want a %q validation error, got %v", field, err)
	}
}

func TestAssignValidation(t *testing.T) {
	f := newFixture(t)
	a := f.a.Shipment.ID
	_, err := f.assign(a, f.s1, f.at(0, -6), "")
	fieldErr(t, err, "from")
	_, err = f.assign(a, f.s1, "2026-12-07 09:00", "")
	fieldErr(t, err, "from")
	_, err = f.assign(a, f.s1, f.at(1, 0), f.at(1, 0))
	fieldErr(t, err, "to")
	_, err = f.assign(a, f.s1, f.at(1, 0), f.at(0, 30))
	fieldErr(t, err, "to")
	_, err = f.assign(a, f.s1, f.at(0, 0), f.at(24*90+1, 0))
	fieldErr(t, err, "to")
	_, err = f.assign(a, f.s1, f.at(24*367, 0), "")
	fieldErr(t, err, "from")
	_, err = f.svc.Assign(f.ctx, f.org, a, f.by, shipments.NewAssignment{DeviceID: "S-1"})
	fieldErr(t, err, "deviceId")
	for name, dev := range map[string]uuid.UUID{"gateway": f.gw, "revoked": f.revoked, "other org": f.other, "unknown": uuid.New()} {
		_, err := f.assign(a, dev, "", "")
		var v *shipments.ValidationError
		if !errors.As(err, &v) || v.Fields["deviceId"] == "" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := f.svc.Assign(f.ctx, f.otherOrg, a, f.by, shipments.NewAssignment{DeviceID: f.other.String()}); !errors.Is(err, shipments.ErrNotFound) {
		t.Errorf("shipment of another org: %v", err)
	}

	// Backdating within the tolerance is fine; "now" is the default.
	got := f.mustAssign(a, f.s1, f.at(0, -5), f.at(2, 0))
	if !got.From.Equal(f.clock.Add(-5*time.Minute)) || got.To == nil || got.Status != shipments.AssignmentActive || got.DeviceSerial != "S-1" {
		t.Fatalf("%+v", got)
	}
	open := f.mustAssign(a, f.s2, "", "")
	if !open.From.Equal(f.clock) || open.To != nil {
		t.Fatalf("%+v", open)
	}
}

// TestOverlapRules covers touching, nested, open-ended and cross-shipment
// periods of one device.
func TestOverlapRules(t *testing.T) {
	f := newFixture(t)
	a, b := f.a.Shipment.ID, f.b.Shipment.ID
	first := f.mustAssign(a, f.s1, f.at(1, 0), f.at(3, 0))

	cases := []struct {
		name     string
		shipment uuid.UUID
		from, to string
		overlap  bool
	}{
		{"same period, other shipment", b, f.at(1, 0), f.at(3, 0), true},
		{"nested", b, f.at(1, 30), f.at(2, 0), true},
		{"covers it", a, f.at(0, 30), f.at(4, 0), true},
		{"starts inside", b, f.at(2, 59), f.at(5, 0), true},
		{"open end from before", b, f.at(0, 0), "", true},
		{"ends exactly when it starts", b, f.at(0, 0), f.at(1, 0), false},
		{"starts exactly when it ends", b, f.at(3, 0), f.at(4, 0), false},
	}
	for _, c := range cases {
		_, err := f.assign(c.shipment, f.s1, c.from, c.to)
		var ov *shipments.OverlapError
		switch {
		case c.overlap && (!errors.As(err, &ov) || len(ov.Conflicts) != 1 || ov.Conflicts[0].ID != first.ID):
			t.Errorf("%s: want overlap with %s, got %v", c.name, first.ID, err)
		case !c.overlap && err != nil:
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// Now the device is booked 00:00–04:00 without gaps; an open period
	// from 04:00 is still free, anything earlier lists every conflict.
	f.mustAssign(b, f.s1, f.at(4, 0), "")
	_, err := f.assign(a, f.s1, f.at(0, 30), f.at(5, 0))
	var ov *shipments.OverlapError
	if !errors.As(err, &ov) || len(ov.Conflicts) != 4 {
		t.Fatalf("want 4 conflicts, got %v", err)
	}
	// Another device is not affected.
	f.mustAssign(a, f.s2, f.at(0, 30), f.at(5, 0))
}

func TestEndAssignment(t *testing.T) {
	f := newFixture(t)
	a := f.a.Shipment.ID
	running := f.mustAssign(a, f.s1, "", "")
	future := f.mustAssign(a, f.s2, f.at(5, 0), "")

	f.clock = f.clock.Add(time.Hour)
	ended, err := f.svc.EndAssignment(f.ctx, f.org, a, running.ID, f.by)
	if err != nil || ended.Status != shipments.AssignmentActive || ended.To == nil || !ended.To.Equal(f.clock) || ended.EndedAt == nil {
		t.Fatalf("%+v %v", ended, err)
	}
	if _, err := f.svc.EndAssignment(f.ctx, f.org, a, running.ID, f.by); !errors.Is(err, shipments.ErrAssignmentEnded) {
		t.Fatalf("second end: %v", err)
	}
	// Not started yet: withdrawn, period kept, device free again.
	w, err := f.svc.EndAssignment(f.ctx, f.org, a, future.ID, f.by)
	if err != nil || w.Status != shipments.AssignmentWithdrawn || w.To != nil || !w.From.Equal(future.From) {
		t.Fatalf("%+v %v", w, err)
	}
	f.mustAssign(f.b.Shipment.ID, f.s2, f.at(5, 0), "")
	if _, err := f.svc.EndAssignment(f.ctx, f.org, a, future.ID, f.by); !errors.Is(err, shipments.ErrAssignmentEnded) {
		t.Fatalf("end withdrawn: %v", err)
	}
	// Wrong shipment or organization: not found.
	if _, err := f.svc.EndAssignment(f.ctx, f.org, f.b.Shipment.ID, running.ID, f.by); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("other shipment: %v", err)
	}
	if _, err := f.svc.EndAssignment(f.ctx, f.otherOrg, a, running.ID, f.by); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("other org: %v", err)
	}
}

// TestLifecycleEndsAssignments: delivering closes running periods at the
// delivery time and withdraws later ones; canceling a planned shipment
// releases its devices; delivered shipments take no new assignments.
func TestLifecycleEndsAssignments(t *testing.T) {
	f := newFixture(t)
	a, b := f.a.Shipment, f.b.Shipment
	running := f.mustAssign(a.ID, f.s1, "", "")
	later := f.mustAssign(a.ID, f.s2, f.at(10, 0), f.at(12, 0))
	booked := f.mustAssign(b.ID, f.s2, f.at(20, 0), "")

	start, err := f.svc.Transition(f.ctx, f.org, a.ID, f.by, shipments.ActionStart, shipments.TransitionInput{Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(2 * time.Hour)
	d, err := f.svc.Transition(f.ctx, f.org, a.ID, f.by, shipments.ActionDeliver, shipments.TransitionInput{Version: start.Shipment.Version})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[uuid.UUID]shipments.Assignment{}
	for _, x := range d.Assignments {
		byID[x.ID] = x
	}
	if r := byID[running.ID]; r.To == nil || !r.To.Equal(*d.Shipment.ActualEnd) || r.Status != shipments.AssignmentActive {
		t.Fatalf("running: %+v", r)
	}
	if l := byID[later.ID]; l.Status != shipments.AssignmentWithdrawn {
		t.Fatalf("later: %+v", l)
	}
	if _, err := f.assign(a.ID, f.s1, "", ""); !errors.Is(err, shipments.ErrNotAssignable) {
		t.Fatalf("assign after delivery: %v", err)
	}
	// S-1 is free after the delivery time.
	f.mustAssign(b.ID, f.s1, "", f.at(1, 0))

	if _, err := f.svc.Transition(f.ctx, f.org, b.ID, f.by, shipments.ActionCancel, shipments.TransitionInput{Version: 1, Reason: "order withdrawn"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.svc.GetShipment(f.ctx, f.org, b.ID)
	for _, x := range got.Assignments {
		if x.ID == booked.ID && x.Status != shipments.AssignmentWithdrawn {
			t.Fatalf("booked after cancel: %+v", x)
		}
		if x.Status == shipments.AssignmentActive && (x.To == nil || x.To.After(*got.Shipment.CanceledAt)) {
			t.Fatalf("still open after cancel: %+v", x)
		}
	}
}

func TestEndAtTable(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	h := func(n int) *time.Time { v := t0.Add(time.Duration(n) * time.Hour); return &v }
	act := func(from int, to *time.Time) shipments.Assignment {
		return shipments.Assignment{From: *h(from), To: to, Status: shipments.AssignmentActive}
	}
	cases := []struct {
		name    string
		a       shipments.Assignment
		at      int
		ok      bool
		status  shipments.AssignmentStatus
		wantEnd *time.Time
	}{
		{"open, running", act(0, nil), 2, true, shipments.AssignmentActive, h(2)},
		{"closed, running", act(0, h(5)), 2, true, shipments.AssignmentActive, h(2)},
		{"ends exactly now", act(0, h(2)), 2, false, shipments.AssignmentActive, h(2)},
		{"already ended", act(0, h(1)), 2, false, shipments.AssignmentActive, h(1)},
		{"starts now", act(2, nil), 2, true, shipments.AssignmentWithdrawn, nil},
		{"starts later", act(3, h(4)), 2, true, shipments.AssignmentWithdrawn, h(4)},
		{"withdrawn", shipments.Assignment{From: *h(3), Status: shipments.AssignmentWithdrawn}, 2, false, shipments.AssignmentWithdrawn, nil},
	}
	for _, c := range cases {
		got, ok := shipments.EndAt(c.a, *h(c.at))
		if ok != c.ok || got.Status != c.status || (got.To == nil) != (c.wantEnd == nil) || (got.To != nil && !got.To.Equal(*c.wantEnd)) {
			t.Errorf("%s: %+v %v", c.name, got, ok)
		}
	}
}

func TestReadingsWindowAndResolution(t *testing.T) {
	f := newFixture(t)
	a := f.a.Shipment.ID
	start := f.clock
	// Nothing assigned: empty series over the planned start.
	r, err := f.svc.Readings(f.ctx, f.org, a, shipments.ReadingsQuery{})
	if err != nil || len(r.Series) != 0 || r.Limits.MaxCMilli != 8000 {
		t.Fatalf("%+v %v", r, err)
	}

	s1 := f.mustAssign(a, f.s1, "", f.at(2, 0))
	f.mustAssign(f.b.Shipment.ID, f.s1, f.at(2, 0), "")
	// Readings every 30 s for 3 hours on S-1; only the first 2 hours
	// belong to A. One reading of another org's device is ignored.
	for i := range 360 {
		f.store.AddReading(shipmentstest.Reading{OrgID: f.org, DeviceID: f.s1, MeasuredAt: start.Add(time.Duration(i) * 30 * time.Second), TempMilli: int32(4000 + i%7), DoorOpen: i == 5})
	}
	f.store.AddReading(shipmentstest.Reading{OrgID: f.otherOrg, DeviceID: f.other, MeasuredAt: start.Add(time.Minute), TempMilli: 9999})
	f.clock = start.Add(4 * time.Hour)
	rel := func(h, m int) string {
		return start.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).Format(time.RFC3339)
	}

	r, err = f.svc.Readings(f.ctx, f.org, a, shipments.ReadingsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Resolution != shipments.ResolutionRaw || !r.From.Equal(s1.From) || !r.To.Equal(*s1.To) || len(r.Series) != 1 || len(r.Series[0].Points) != 240 {
		t.Fatalf("raw: %s %s..%s %d series", r.Resolution, r.From, r.To, len(r.Series))
	}
	if p := r.Series[0].Points[5]; p.N != 1 || p.DoorOpen != 1 || p.MinMilli != p.MaxMilli {
		t.Fatalf("raw point: %+v", p)
	}

	r, err = f.svc.Readings(f.ctx, f.org, a, shipments.ReadingsQuery{Resolution: "15m"})
	if err != nil || len(r.Series[0].Points) != 8 {
		t.Fatalf("15m: %+v %v", r, err)
	}
	b0 := r.Series[0].Points[0]
	if b0.N != 30 || b0.MinMilli != 4000 || b0.MaxMilli != 4006 || b0.DoorOpen != 1 || !b0.At.Equal(start) {
		t.Fatalf("first bucket: %+v", b0)
	}
	r, err = f.svc.Readings(f.ctx, f.org, a, shipments.ReadingsQuery{Resolution: "1m", From: rel(0, 10), To: rel(0, 20)})
	if err != nil || len(r.Series[0].Points) != 10 || r.Series[0].Points[0].N != 2 {
		t.Fatalf("1m window: %+v %v", r, err)
	}

	for q, field := range map[shipments.ReadingsQuery]string{
		{Resolution: "5m"}:                            "resolution",
		{From: "yesterday"}:                           "from",
		{From: rel(1, 0), To: rel(0, 0)}:              "to",
		{From: rel(-24*98, 0), To: rel(0, 0)}:         "to",
		{Resolution: "1m", From: rel(-24*8, 0)}:       "resolution",
		{Resolution: "raw", From: rel(0, 0), To: "x"}: "to",
	} {
		_, err := f.svc.Readings(f.ctx, f.org, a, q)
		fieldErr(t, err, field)
	}
	if _, err := f.svc.Readings(f.ctx, f.otherOrg, a, shipments.ReadingsQuery{}); !errors.Is(err, shipments.ErrNotFound) {
		t.Fatalf("other org: %v", err)
	}
}

func TestAutoResolution(t *testing.T) {
	for d, want := range map[time.Duration]shipments.Resolution{
		time.Hour:          shipments.ResolutionRaw,
		6 * time.Hour:      shipments.ResolutionRaw,
		6*time.Hour + 1:    shipments.Resolution1m,
		7 * 24 * time.Hour: shipments.Resolution1m,
		8 * 24 * time.Hour: shipments.Resolution15m,
	} {
		if got := shipments.AutoResolution(d); got != want {
			t.Errorf("%s: %s, want %s", d, got, want)
		}
	}
}
