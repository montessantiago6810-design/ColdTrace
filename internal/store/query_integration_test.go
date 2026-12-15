//go:build integration

package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

// TestShipmentQueryOnPostgres runs the typed list filter (the target of
// natural-language filters) against the SQL: leg conditions match any leg,
// sites ignore case and padding, dates are inclusive UTC days of the
// planned start, alert conditions follow the alerts table, and another
// organization's rows never match.
func TestShipmentQueryOnPostgres(t *testing.T) {
	f := evalSetup(t)
	ctx := context.Background()
	openExcursionAlert(t, f)

	other := []shipments.LegInput{{Origin: "Bergen Port", Destination: "Site B", Mode: "sea",
		PlannedDeparture: "2026-12-10T22:30:00Z", PlannedArrival: "2026-12-11T09:00:00Z"}}
	if _, err := f.svc.CreateShipment(ctx, f.nordic.ID, f.dana, shipments.NewShipment{
		Reference: "EV-2", ProfileID: f.ship.Shipment.ProfileID.String(), Legs: other,
	}); err != nil {
		t.Fatal(err)
	}

	list := func(q shipments.Query) string {
		t.Helper()
		if bad := q.Normalize().Validate(); bad != nil {
			t.Fatalf("%+v: %v", q, bad)
		}
		lf := shipments.ListFilter{OrgID: f.nordic.ID}
		q.Normalize().Apply(&lf)
		got, err := f.svc.ListShipments(ctx, lf)
		if err != nil {
			t.Fatal(err)
		}
		refs := make([]string, len(got))
		for i, s := range got {
			refs[i] = s.Reference
		}
		return strings.Join(refs, ",")
	}
	for _, c := range []struct {
		q    shipments.Query
		want string
	}{
		{shipments.Query{}, "EV-2,EV-1"},
		{shipments.Query{Mode: shipments.ModeAir}, "EV-1"},      // second leg
		{shipments.Query{Destination: "  madrid HUB "}, "EV-1"}, // case and padding
		{shipments.Query{Destination: "Madrid"}, ""},            // whole names only
		{shipments.Query{Origin: "gardermoen"}, "EV-1"},         // any leg
		{shipments.Query{Destination: "site b", Mode: "sea"}, "EV-2"},
		{shipments.Query{PlannedFrom: "2026-12-10", PlannedTo: "2026-12-10"}, "EV-2"}, // 22:30Z is still the 10th
		{shipments.Query{PlannedFrom: "2026-12-11"}, ""},
		{shipments.Query{PlannedTo: "2026-12-09"}, "EV-1"},
		{shipments.Query{PlannedTo: "2026-12-07"}, ""},
		{shipments.Query{PlannedFrom: "2026-12-08", PlannedTo: "2026-12-08"}, "EV-1"},
		{shipments.Query{Alert: "excursion_duration"}, "EV-1"},
		{shipments.Query{Alert: shipments.AlertAny}, "EV-1"},
		{shipments.Query{Alert: "data_gap"}, ""},
		{shipments.Query{Status: shipments.StatusInTransit, Alert: shipments.AlertAny, Mode: "road"}, "EV-1"},
		{shipments.Query{Status: shipments.StatusPlanned, Alert: shipments.AlertAny}, ""},
	} {
		if got := list(c.q); got != c.want {
			t.Errorf("%+v: %q, want %q", c.q, got, c.want)
		}
	}
	other2, err := f.svc.ListShipments(ctx, shipments.ListFilter{OrgID: f.fresh.ID, AlertRule: shipments.AlertAny})
	if err != nil || len(other2) != 0 {
		t.Fatalf("fresh: %v %v", other2, err)
	}
}
