package shipments_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

func TestAlertKindsAreRuleKinds(t *testing.T) {
	want := []string{shipments.AlertAny}
	for _, r := range []rules.Rule{rules.RuleThreshold, rules.RuleDuration, rules.RuleCumulative, rules.RuleGap, rules.RuleMKT} {
		want = append(want, string(r))
	}
	if !slices.Equal(shipments.AlertKinds, want) {
		t.Fatalf("%v, want %v", shipments.AlertKinds, want)
	}
}

func TestQueryValuesRoundTripAndApply(t *testing.T) {
	q := shipments.Query{
		Status: shipments.StatusInTransit, Mode: shipments.ModeRoad, Origin: "Oslo DC", Destination: "Site B",
		PlannedFrom: "2026-12-14", PlannedTo: "2026-12-15", Alert: "data_gap",
	}
	if back := shipments.QueryFromValues(q.Values()); back != q {
		t.Fatalf("%+v", back)
	}
	if q.Validate() != nil || !(shipments.Query{}).Empty() || (shipments.Query{}).Values().Encode() != "" {
		t.Fatal("unexpected")
	}
	var f shipments.ListFilter
	q.Apply(&f)
	from, before := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	if !f.PlannedFrom.Equal(from) || !f.PlannedBefore.Equal(before) || f.AlertRule != "data_gap" || f.Destination != "Site B" {
		t.Fatalf("%+v", f)
	}
}

func TestQueryValidate(t *testing.T) {
	for _, c := range []struct {
		q    shipments.Query
		want []string
	}{
		{shipments.Query{PlannedFrom: "2026-02-29"}, []string{"plannedFrom"}},
		{shipments.Query{PlannedTo: "2026-1-5"}, []string{"plannedTo"}},
		{shipments.Query{PlannedFrom: "2025-12-15", PlannedTo: "2026-12-15"}, nil}, // 366 days, inclusive
		{shipments.Query{PlannedFrom: "2025-12-14", PlannedTo: "2026-12-15"}, []string{"plannedTo"}},
		{shipments.Query{PlannedFrom: "2026-12-15", PlannedTo: "2026-12-15"}, nil},
		{shipments.Query{Status: "lost", Mode: "boat", Alert: "late"}, []string{"alert", "mode", "status"}},
		{shipments.Query{Origin: "a\tb", Destination: "x\u202ey"}, []string{"destination", "origin"}},
	} {
		var got []string
		for k := range c.q.Validate() {
			got = append(got, k)
		}
		slices.Sort(got)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: %v, want %v", c.q, got, c.want)
		}
	}
}
