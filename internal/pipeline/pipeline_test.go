package pipeline

import (
	"strings"
	"testing"
	"time"
)

func dur(d time.Duration) *time.Duration { return &d }
func at(t time.Time) *time.Time          { return &t }

var now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func healthy() Health {
	return Health{
		GeneratedAt: now,
		Ingest: Ingest{
			LastReceivedAt: at(now.Add(-20 * time.Second)), LiveReadings: 120, LagP50: dur(800 * time.Millisecond), LagP95: dur(3 * time.Second),
			Hours: []HourCounts{{Hour: now.Add(-time.Hour), Received: 100, Inserted: 98, Duplicates: 2}, {Hour: now, Received: 20, Inserted: 20}},
		},
		Evaluator: Evaluator{Live: 3, OldestCheckAt: at(now.Add(-10 * time.Second)), MaxWatermarkLag: dur(5 * time.Minute)},
		Devices:   Devices{Watched: 3},
	}
}

func byID(checks []Check) map[string]Check {
	out := map[string]Check{}
	for _, c := range checks {
		out[c.ID] = c
	}
	return out
}

func TestAssessHealthy(t *testing.T) {
	overall, checks := DefaultPolicy.Assess(healthy())
	if overall != StatusOK {
		t.Fatalf("overall %s: %+v", overall, checks)
	}
	ids := make([]string, len(checks))
	for i, c := range checks {
		ids[i] = c.ID
		if c.Status != StatusOK {
			t.Errorf("%s = %s (%s)", c.ID, c.Status, c.Message)
		}
	}
	if strings.Join(ids, ",") != "ingest_lag,dropped_readings,evaluator,notification_delivery,dead_jobs,stale_sensors" {
		t.Fatalf("order %v", ids)
	}
	c := byID(checks)
	if c[CheckIngestLag].Message != "95% of 120 live readings arrived within 3 s of being measured." ||
		!strings.Contains(c[CheckDropped].Message, "All 120 readings") || !strings.Contains(c[CheckDropped].Message, "2 duplicates") {
		t.Fatalf("messages %+v", checks)
	}
}

func TestAssessIdle(t *testing.T) {
	overall, checks := DefaultPolicy.Assess(Health{GeneratedAt: now})
	// Nothing moving: idle, except the queue checks, which are fine.
	if overall != StatusOK {
		t.Fatalf("overall %s", overall)
	}
	c := byID(checks)
	for _, id := range []string{CheckIngestLag, CheckDropped, CheckEvaluator, CheckStaleSensors} {
		if c[id].Status != StatusIdle {
			t.Errorf("%s = %s", id, c[id].Status)
		}
	}
}

func TestAssessThresholds(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Health)
		check  string
		want   Status
	}{
		{"lag at the warning limit", func(h *Health) { h.Ingest.LagP95 = dur(2 * time.Minute) }, CheckIngestLag, StatusOK},
		{"lag past warning", func(h *Health) { h.Ingest.LagP95 = dur(2*time.Minute + time.Second) }, CheckIngestLag, StatusWarning},
		{"lag past critical", func(h *Health) { h.Ingest.LagP95 = dur(11 * time.Minute) }, CheckIngestLag, StatusCritical},
		{"dropped readings", func(h *Health) { h.Ingest.Hours[0].Dropped, h.Ingest.Hours[0].Received = 4, 104 }, CheckDropped, StatusWarning},
		{"evaluator slow", func(h *Health) { h.Evaluator.OldestCheckAt = at(now.Add(-2 * time.Minute)) }, CheckEvaluator, StatusWarning},
		{"evaluator stopped", func(h *Health) { h.Evaluator.OldestCheckAt = at(now.Add(-6 * time.Minute)) }, CheckEvaluator, StatusCritical},
		{"evaluator never ran", func(h *Health) { h.Evaluator.OldestCheckAt = nil }, CheckEvaluator, StatusWarning},
		{"new assignment not yet visited", func(h *Health) { h.Evaluator.NeverChecked = 1 }, CheckEvaluator, StatusWarning},
		{"outbox waiting briefly", func(h *Health) { h.Outbox = Outbox{Pending: 2, OldestAt: at(now.Add(-30 * time.Second))} }, CheckDelivery, StatusOK},
		{"outbox stuck (alerter down)", func(h *Health) { h.Outbox = Outbox{Pending: 2, OldestAt: at(now.Add(-11 * time.Minute))} }, CheckDelivery, StatusCritical},
		{"jobs waiting on retries", func(h *Health) {
			h.Jobs = Jobs{Queued: 1, Retrying: 1, OldestDueAt: at(now.Add(-3 * time.Minute))}
		}, CheckDelivery, StatusWarning},
		{"retry due in the future", func(h *Health) { h.Jobs = Jobs{Queued: 1, Retrying: 1, OldestDueAt: at(now.Add(time.Minute))} }, CheckDelivery, StatusOK},
		{"dead jobs", func(h *Health) { h.Jobs.Dead = 2 }, CheckDeadJobs, StatusWarning},
		{"stale sensors", func(h *Health) { h.Devices.StaleCount = 1 }, CheckStaleSensors, StatusWarning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthy()
			tc.change(&h)
			overall, checks := DefaultPolicy.Assess(h)
			got := byID(checks)[tc.check]
			if got.Status != tc.want {
				t.Fatalf("%s = %s (%s), want %s", tc.check, got.Status, got.Message, tc.want)
			}
			if overall.rank() < got.Status.rank() {
				t.Fatalf("overall %s below %s", overall, got.Status)
			}
		})
	}
}

func TestTotals(t *testing.T) {
	got := healthy().Ingest.Totals()
	if got != (HourCounts{Received: 120, Inserted: 118, Duplicates: 2}) {
		t.Fatalf("%+v", got)
	}
}

func TestHuman(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "0 s", 1499 * time.Millisecond: "1 s", 59 * time.Second: "59 s", time.Minute: "1 min", 61 * time.Minute: "1 h 1 min",
		2 * time.Hour: "2 h", 90*time.Second + 400*time.Millisecond: "1 min",
	} {
		if got := Human(d); got != want {
			t.Errorf("Human(%s) = %q, want %q", d, got, want)
		}
	}
}
