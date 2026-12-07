package shipments

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func i32(v int32) *int32 { return &v }

func validLimits() LimitsInput {
	return LimitsInput{MinCMilli: i32(2000), MaxCMilli: i32(8000), MaxExcursionMin: i32(30), MaxCumulativeMin: i32(120), MKTLimitCMilli: i32(8000)}
}

// TestLifecycleTable checks every status × action pair against the
// charter's state machine; anything not listed must be refused.
func TestLifecycleTable(t *testing.T) {
	allowed := map[Status]map[Action]Status{
		StatusPlanned:   {ActionStart: StatusInTransit, ActionCancel: StatusCanceled},
		StatusInTransit: {ActionDeliver: StatusDelivered},
		StatusDelivered: {ActionClose: StatusClosed},
	}
	for _, s := range Statuses {
		for _, a := range []Action{ActionCreate, ActionStart, ActionDeliver, ActionClose, ActionCancel, "reopen", ""} {
			to, err := Next(s, a)
			want, ok := allowed[s][a]
			switch {
			case ok && (err != nil || to != want):
				t.Errorf("%s + %s = %q, %v; want %s", s, a, to, err, want)
			case !ok && !errors.Is(err, ErrInvalidTransition):
				t.Errorf("%s + %s = %q, %v; want ErrInvalidTransition", s, a, to, err)
			}
		}
		if got := AllowedActions(s); len(got) != len(allowed[s]) {
			t.Errorf("AllowedActions(%s) = %v", s, got)
		}
		if s.Final() != (len(allowed[s]) == 0) {
			t.Errorf("%s: Final() = %v", s, s.Final())
		}
	}
	if Status("lost").Valid() || !StatusClosed.Valid() {
		t.Error("Valid")
	}
}

func TestValidateProfile(t *testing.T) {
	org, by := uuid.New(), uuid.New()
	p, err := validateProfile(org, by, NewProfile{Code: " VAX-2-8 ", Name: " Vaccines 2–8 °C ", Limits: validLimits()})
	if err != nil {
		t.Fatal(err)
	}
	if p.Code != "VAX-2-8" || p.Name != "Vaccines 2–8 °C" || p.Limits.ActivationEnergyJPerMol != DefaultActivationEnergy || *p.Limits.MKTLimitCMilli != 8000 {
		t.Fatalf("%+v", p)
	}

	cases := []struct {
		name  string
		edit  func(*NewProfile)
		field string
	}{
		{"code empty", func(n *NewProfile) { n.Code = "" }, "code"},
		{"code with space", func(n *NewProfile) { n.Code = "VAX 2" }, "code"},
		{"code too long", func(n *NewProfile) { n.Code = strings.Repeat("a", 41) }, "code"},
		{"name blank", func(n *NewProfile) { n.Name = "   " }, "name"},
		{"min missing", func(n *NewProfile) { n.Limits.MinCMilli = nil }, "minCMilli"},
		{"max missing", func(n *NewProfile) { n.Limits.MaxCMilli = nil }, "maxCMilli"},
		{"min equals max", func(n *NewProfile) { n.Limits.MinCMilli = i32(8000) }, "maxCMilli"},
		{"max below min", func(n *NewProfile) { n.Limits.MaxCMilli = i32(1000) }, "maxCMilli"},
		{"min too cold", func(n *NewProfile) { n.Limits.MinCMilli = i32(-100001) }, "minCMilli"},
		{"max too hot", func(n *NewProfile) { n.Limits.MaxCMilli = i32(100001) }, "maxCMilli"},
		{"negative excursion", func(n *NewProfile) { n.Limits.MaxExcursionMin = i32(-1) }, "maxExcursionMin"},
		{"cumulative over 30 days", func(n *NewProfile) { n.Limits.MaxCumulativeMin = i32(43201) }, "maxCumulativeMin"},
		{"excursion above cumulative", func(n *NewProfile) { n.Limits.MaxExcursionMin = i32(121) }, "maxCumulativeMin"},
		{"mkt outside range", func(n *NewProfile) { n.Limits.MKTLimitCMilli = i32(8001) }, "mktLimitCMilli"},
		{"activation energy low", func(n *NewProfile) { n.Limits.ActivationEnergyJPerMol = i32(19999) }, "activationEnergyJPerMol"},
		{"note too long", func(n *NewProfile) { n.Note = strings.Repeat("é", 501) }, "note"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := NewProfile{Code: "VAX", Name: "Vaccines", Limits: validLimits()}
			tc.edit(&in)
			_, err := validateProfile(org, by, in)
			var verr *ValidationError
			if !errors.As(err, &verr) || verr.Fields[tc.field] == "" {
				t.Fatalf("err = %v, want a problem with %s", err, tc.field)
			}
		})
	}

	// Edge values are accepted: zero tolerance, 30 days, no MKT rule.
	edge := NewProfile{Code: "FROZEN", Name: "Frozen", Limits: LimitsInput{
		MinCMilli: i32(-100000), MaxCMilli: i32(-15000), MaxExcursionMin: i32(0), MaxCumulativeMin: i32(43200),
		ActivationEnergyJPerMol: i32(300000),
	}}
	if p, err := validateProfile(org, by, edge); err != nil || p.Limits.MKTLimitCMilli != nil {
		t.Fatalf("edge profile: %+v, %v", p, err)
	}
}

func TestValidateVersionNeedsBaseAndNote(t *testing.T) {
	_, err := validateVersion(uuid.New(), uuid.New(), uuid.New(), NewVersion{Limits: validLimits()})
	var verr *ValidationError
	if !errors.As(err, &verr) || verr.Fields["baseVersion"] == "" || verr.Fields["note"] == "" {
		t.Fatalf("err = %v", err)
	}
	if _, err := validateVersion(uuid.New(), uuid.New(), uuid.New(), NewVersion{BaseVersion: 1, Limits: validLimits(), Note: "Narrower excursion"}); err != nil {
		t.Fatal(err)
	}
}

func TestLimitsEqual(t *testing.T) {
	a := Limits{MinCMilli: 2000, MaxCMilli: 8000, MKTLimitCMilli: i32(8000)}
	b := a
	b.MKTLimitCMilli = i32(8000)
	if !a.Equal(b) {
		t.Fatal("same values differ")
	}
	b.MKTLimitCMilli = nil
	if a.Equal(b) || b.Equal(a) {
		t.Fatal("nil MKT equals a set one")
	}
	b = a
	b.MaxExcursionMin = 1
	if a.Equal(b) {
		t.Fatal("different excursion equal")
	}
}

var now = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

func svc() *Service { return NewService(nil, func() time.Time { return now }) }

func legs() []LegInput {
	return []LegInput{
		{Origin: "Oslo DC", Destination: "Gardermoen", Mode: "road", PlannedDeparture: "2026-12-08T06:00:00+01:00", PlannedArrival: "2026-12-08T07:30:00+01:00"},
		{Origin: "Gardermoen", Destination: "Madrid Hub", Mode: "air", PlannedDeparture: "2026-12-08T09:00:00+01:00", PlannedArrival: "2026-12-08T13:10:00+01:00"},
	}
}

func TestValidateShipment(t *testing.T) {
	org, by, prof := uuid.New(), uuid.New(), uuid.New()
	p, err := svc().validateShipment(org, by, NewShipment{Reference: " SHP-2026/0001 ", ProfileID: prof.String(), Legs: legs()})
	if err != nil {
		t.Fatal(err)
	}
	if p.Reference != "SHP-2026/0001" || len(p.Legs) != 2 || p.Legs[1].Seq != 2 {
		t.Fatalf("%+v", p)
	}
	if !p.PlannedStart.Equal(time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)) || p.PlannedStart.Location() != time.UTC {
		t.Fatalf("planned start %v", p.PlannedStart)
	}
	if !p.PlannedEnd.Equal(time.Date(2026, 12, 8, 12, 10, 0, 0, time.UTC)) {
		t.Fatalf("planned end %v", p.PlannedEnd)
	}

	cases := []struct {
		name  string
		edit  func(*NewShipment)
		field string
	}{
		{"reference empty", func(n *NewShipment) { n.Reference = "" }, "reference"},
		{"reference with space", func(n *NewShipment) { n.Reference = "SHP 1" }, "reference"},
		{"profile id malformed", func(n *NewShipment) { n.ProfileID = "prof_2_8c" }, "profileId"},
		{"no legs", func(n *NewShipment) { n.Legs = nil }, "legs"},
		{"eleven legs", func(n *NewShipment) { n.Legs = make([]LegInput, 11) }, "legs"},
		{"same origin and destination", func(n *NewShipment) { n.Legs[0].Destination = "Oslo DC" }, "legs[0].destination"},
		{"unknown mode", func(n *NewShipment) { n.Legs[1].Mode = "drone" }, "legs[1].mode"},
		{"time without offset", func(n *NewShipment) { n.Legs[0].PlannedDeparture = "2026-12-08T06:00:00" }, "legs[0].plannedDeparture"},
		{"arrival before departure", func(n *NewShipment) { n.Legs[0].PlannedArrival = "2026-12-08T05:00:00+01:00" }, "legs[0].plannedArrival"},
		{"route not contiguous", func(n *NewShipment) { n.Legs[1].Origin = "Bergen" }, "legs[1].origin"},
		{"next leg departs before arrival", func(n *NewShipment) { n.Legs[1].PlannedDeparture = "2026-12-08T07:00:00+01:00" }, "legs[1].plannedDeparture"},
		{"route longer than 90 days", func(n *NewShipment) { n.Legs[1].PlannedArrival = "2027-03-10T00:00:00Z" }, "legs"},
		{"starts more than a year ahead", func(n *NewShipment) {
			n.Legs = []LegInput{{Origin: "A", Destination: "B", Mode: "sea", PlannedDeparture: "2028-01-01T00:00:00Z", PlannedArrival: "2028-01-02T00:00:00Z"}}
		}, "legs[0].plannedDeparture"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := NewShipment{Reference: "SHP-1", ProfileID: prof.String(), Legs: legs()}
			tc.edit(&in)
			_, err := svc().validateShipment(org, by, in)
			var verr *ValidationError
			if !errors.As(err, &verr) || verr.Fields[tc.field] == "" {
				t.Fatalf("err = %v, want a problem with %s", err, tc.field)
			}
		})
	}
}

func TestTransitionInputRules(t *testing.T) {
	ctx := context.Background()
	s := svc() // nil store: every case must stop before reaching it
	id := uuid.New()
	for _, tc := range []struct {
		name  string
		a     Action
		in    TransitionInput
		field string
	}{
		{"missing version", ActionStart, TransitionInput{}, "version"},
		{"cancel without reason", ActionCancel, TransitionInput{Version: 1, Reason: "  "}, "reason"},
		{"reason too long", ActionDeliver, TransitionInput{Version: 2, Reason: strings.Repeat("x", 501)}, "reason"},
	} {
		_, err := s.Transition(ctx, id, id, id, tc.a, tc.in)
		var verr *ValidationError
		if !errors.As(err, &verr) || verr.Fields[tc.field] == "" {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	if _, err := s.Transition(ctx, id, id, id, ActionCreate, TransitionInput{Version: 1}); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("create as a transition: %v", err)
	}
}

func TestCursorRoundTrip(t *testing.T) {
	c := Cursor{CreatedAt: time.Date(2026, 12, 7, 9, 30, 0, 123456000, time.UTC), ID: uuid.New()}
	got, err := DecodeCursor(c.Encode())
	if err != nil || !got.CreatedAt.Equal(c.CreatedAt) || got.ID != c.ID {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range []string{"", "!!", "bm90LWEtY3Vyc29y", c.Encode() + "x"} {
		if _, err := DecodeCursor(bad); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("DecodeCursor(%q) = %v", bad, err)
		}
	}
	// Upper-case UUIDs decode to the same id but are not the canonical
	// form Encode produces, so they are refused too.
	upper := []byte("1765099800000000_" + strings.ToUpper(c.ID.String()))
	if _, err := DecodeCursor(base64.RawURLEncoding.EncodeToString(upper)); !errors.Is(err, ErrInvalidCursor) {
		t.Errorf("non-canonical cursor accepted: %v", err)
	}
}
