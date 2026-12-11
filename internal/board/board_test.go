package board

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

var now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) *time.Time {
	t := now.Add(-d)
	return &t
}

func row(ref, status string) Row {
	return Row{
		ShipmentID: uuid.New(), Reference: ref, Status: status, ActiveSensors: 1, LastReadingAt: ago(time.Minute),
		PlannedEnd: now.Add(24 * time.Hour),
	}
}

func TestFreshnessBadges(t *testing.T) {
	p := DefaultPolicy
	cases := []struct {
		name string
		r    Row
		want Freshness
	}{
		{"fresh at the limit", Row{ActiveSensors: 1, LastReadingAt: ago(3 * time.Minute)}, FreshnessFresh},
		{"delayed just after", Row{ActiveSensors: 1, LastReadingAt: ago(3*time.Minute + time.Second)}, FreshnessDelayed},
		{"delayed at the stale limit", Row{ActiveSensors: 1, LastReadingAt: ago(15 * time.Minute)}, FreshnessDelayed},
		{"stale after", Row{ActiveSensors: 1, LastReadingAt: ago(15*time.Minute + time.Second)}, FreshnessStale},
		{"reading from the future counts as fresh", Row{ActiveSensors: 1, LastReadingAt: ago(-time.Hour)}, FreshnessFresh},
		{"no readings", Row{ActiveSensors: 2}, FreshnessNoData},
		{"no sensor", Row{LastReadingAt: ago(time.Minute)}, FreshnessNoSensor},
	}
	for _, c := range cases {
		got, age := p.FreshnessOf(c.r, now)
		if got != c.want {
			t.Errorf("%s: freshness = %s, want %s", c.name, got, c.want)
		}
		if (age == nil) != (c.r.LastReadingAt == nil || c.r.ActiveSensors == 0) {
			t.Errorf("%s: age = %v", c.name, age)
		}
		if age != nil && *age < 0 {
			t.Errorf("%s: negative age %v", c.name, *age)
		}
	}
}

func TestClassifyTiersAndReasons(t *testing.T) {
	p := DefaultPolicy
	escalated := row("E", "in_transit")
	escalated.OpenAlerts, escalated.MaxEscalation, escalated.OldestOpenAlertAt = 1, 2, ago(time.Hour)
	escalated.LastReadingAt = ago(time.Hour)

	open := row("O", "delivered")
	open.OpenAlerts, open.OldestOpenAlertAt = 1, ago(time.Minute)

	stale := row("S", "in_transit")
	stale.LastReadingAt = ago(time.Hour)
	stale.AcknowledgedAlerts = 1

	staleDelivered := row("SD", "delivered")
	staleDelivered.LastReadingAt = ago(time.Hour)

	noSensor := row("N", "in_transit")
	noSensor.ActiveSensors = 0

	planned := row("P", "planned")
	planned.ActiveSensors, planned.LastReadingAt = 0, nil

	cases := []struct {
		r       Row
		tier    Tier
		reasons []Reason
	}{
		{escalated, TierEscalated, []Reason{ReasonEscalatedAlert, ReasonStaleData}},
		{open, TierOpenAlert, []Reason{ReasonOpenAlert, ReasonAwaitingClose}},
		{stale, TierBlind, []Reason{ReasonStaleData, ReasonAcknowledgedAlert}},
		{staleDelivered, TierAwaitingClose, []Reason{ReasonAwaitingClose}},
		{noSensor, TierBlind, []Reason{ReasonNoSensor}},
		{planned, TierPlanned, []Reason{}},
	}
	for _, c := range cases {
		e := p.Classify(c.r, now)
		if e.Tier != c.tier || !slices.Equal(e.Reasons, c.reasons) {
			t.Errorf("%s: tier %d reasons %v, want %d %v", c.r.Reference, e.Tier, e.Reasons, c.tier, c.reasons)
		}
	}
}

func TestRankOrder(t *testing.T) {
	p := DefaultPolicy
	mk := func(ref, status string, f func(*Row)) Row {
		r := row(ref, status)
		f(&r)
		return r
	}
	rows := []Row{
		mk("planned", "planned", func(r *Row) { r.ActiveSensors, r.LastReadingAt = 0, nil }),
		mk("ok-late-end", "in_transit", func(r *Row) { r.PlannedEnd = now.Add(48 * time.Hour) }),
		mk("ok-early-end", "in_transit", func(*Row) {}),
		mk("delivered", "delivered", func(*Row) {}),
		mk("delayed", "in_transit", func(r *Row) { r.LastReadingAt = ago(10 * time.Minute) }),
		mk("acked", "in_transit", func(r *Row) { r.AcknowledgedAlerts = 2 }),
		mk("stale-1h", "in_transit", func(r *Row) { r.LastReadingAt = ago(time.Hour) }),
		mk("no-data", "in_transit", func(r *Row) { r.LastReadingAt = nil }),
		mk("open-new", "in_transit", func(r *Row) { r.OpenAlerts, r.OldestOpenAlertAt = 1, ago(time.Minute) }),
		mk("open-old", "in_transit", func(r *Row) { r.OpenAlerts, r.OldestOpenAlertAt = 3, ago(time.Hour) }),
		mk("esc-1", "in_transit", func(r *Row) { r.OpenAlerts, r.MaxEscalation, r.OldestOpenAlertAt = 1, 1, ago(2*time.Hour) }),
		mk("esc-2", "in_transit", func(r *Row) { r.OpenAlerts, r.MaxEscalation, r.OldestOpenAlertAt = 1, 2, ago(time.Minute) }),
	}
	want := []string{"esc-2", "esc-1", "open-old", "open-new", "no-data", "stale-1h", "acked", "delayed",
		"ok-early-end", "ok-late-end", "delivered", "planned"}

	// Any input order gives the same board.
	for range 20 {
		shuffled := slices.Clone(rows)
		for i := range shuffled {
			j := int(uuid.New()[0]) % len(shuffled)
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		}
		got := []string{}
		for _, e := range p.Rank(shuffled, now) {
			got = append(got, e.Reference)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("order\n got %v\nwant %v", got, want)
		}
	}
}
