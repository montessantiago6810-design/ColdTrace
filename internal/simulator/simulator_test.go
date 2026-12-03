package simulator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
)

var start = time.Date(2027, 3, 4, 12, 0, 0, 0, time.UTC)

func baseConfig() Config {
	return Config{Devices: 5, Seed: 42, Start: start, Interval: time.Minute, Ticks: 120}
}

func runAll(t *testing.T, cfg Config) ([]Message, Summary) {
	t.Helper()
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out []Message
	for !g.Done() {
		_, msgs := g.Tick()
		out = append(out, msgs...)
	}
	return out, g.Summary()
}

type key struct {
	device int
	seq    int64
}

func TestCleanRunSendsEveryReadingOnceInOrder(t *testing.T) {
	msgs, sum := runAll(t, baseConfig())
	if sum.Generated != 5*120 || sum.Sent != 600 || sum.Lost+sum.Duplicates+sum.Delayed != 0 {
		t.Fatalf("summary %+v", sum)
	}
	last := map[int]int64{}
	for _, m := range msgs {
		if prev, ok := last[m.Device]; ok && *m.Payload.Seq != prev+1 {
			t.Fatalf("device %d seq %d after %d", m.Device, *m.Payload.Seq, prev)
		}
		last[m.Device] = *m.Payload.Seq
		// Every payload must pass the ingestor's own validation.
		body, _ := json.Marshal(m.Payload)
		measured, _ := time.Parse(time.RFC3339, *m.Payload.MeasuredAt)
		if _, err := ingest.Decode(uuid.New(), uuid.New(), body, measured, ingest.SourceMQTT); err != nil {
			t.Fatalf("payload %s: %v", body, err)
		}
	}
}

func TestSameSeedSameStream(t *testing.T) {
	cfg := baseConfig()
	cfg.Faults = Faults{DuplicateRate: 0.1, GapRate: 0.02, GapTicks: 5, ReorderRate: 0.1, ReorderMaxDelay: 3, SkewedDevices: 1, Skew: 2 * time.Minute, DoorOpenRate: 0.05}
	a, sa := runAll(t, cfg)
	b, sb := runAll(t, cfg)
	if !reflect.DeepEqual(a, b) || sa != sb {
		t.Fatal("same config and seed produced different streams")
	}
	cfg.Seed++
	c, _ := runAll(t, cfg)
	if reflect.DeepEqual(a, c) {
		t.Fatal("a different seed produced the same stream")
	}
}

func TestFaults(t *testing.T) {
	cfg := baseConfig()
	cfg.Ticks = 500
	cfg.Faults = Faults{DuplicateRate: 0.05, GapRate: 0.01, GapTicks: 7, ReorderRate: 0.05, ReorderMaxDelay: 4, SkewedDevices: 2, Skew: 3 * time.Minute, DoorOpenRate: 0.02}
	msgs, sum := runAll(t, cfg)

	if sum.Duplicates == 0 || sum.Lost == 0 || sum.Delayed == 0 {
		t.Fatalf("faults not injected: %+v", sum)
	}
	if sum.Sent != sum.Generated-sum.Lost+sum.Duplicates || len(msgs) != sum.Sent {
		t.Fatalf("counts do not add up: %+v, %d messages", sum, len(msgs))
	}

	seen := map[key]int{}
	outOfOrder := 0
	maxSeq := map[int]int64{}
	doorOpen := false
	for _, m := range msgs {
		k := key{m.Device, *m.Payload.Seq}
		seen[k]++
		if *m.Payload.Seq < maxSeq[m.Device] {
			outOfOrder++
		}
		maxSeq[m.Device] = max(maxSeq[m.Device], *m.Payload.Seq)
		doorOpen = doorOpen || *m.Payload.DoorOpen

	}
	dups := 0
	for _, n := range seen {
		if n > 2 {
			t.Fatalf("a reading was sent %d times", n)
		}
		dups += n - 1
	}
	if dups != sum.Duplicates || len(seen) != sum.Generated-sum.Lost {
		t.Fatalf("distinct %d dups %d, summary %+v", len(seen), dups, sum)
	}
	if outOfOrder == 0 || !doorOpen {
		t.Fatalf("expected reordering (%d) and door events (%v)", outOfOrder, doorOpen)
	}

	// Gaps skip sequence numbers instead of reusing them.
	first := map[int]int64{}
	for _, m := range msgs {
		if _, ok := first[m.Device]; !ok || *m.Payload.Seq < first[m.Device] {
			first[m.Device] = *m.Payload.Seq
		}
	}
	span := 0
	for d := range cfg.Devices {
		span += int(maxSeq[d] - first[d] + 1)
	}
	if span <= len(seen) {
		t.Fatalf("no sequence gaps: span %d distinct %d", span, len(seen))
	}
}

func TestSkewedClock(t *testing.T) {
	cfg := baseConfig()
	cfg.Ticks = 1
	cfg.Faults = Faults{SkewedDevices: 1, Skew: 90 * time.Second}
	msgs, _ := runAll(t, cfg)
	for _, m := range msgs {
		want := start
		if m.Device == 0 {
			want = start.Add(90 * time.Second)
		}
		if *m.Payload.MeasuredAt != want.Format(time.RFC3339Nano) {
			t.Fatalf("device %d measuredAt %s, want %s", m.Device, *m.Payload.MeasuredAt, want)
		}
	}
}

func TestValidate(t *testing.T) {
	bad := Config{Devices: 0, Interval: time.Millisecond, Ticks: 0, Faults: Faults{
		DuplicateRate: 2, GapRate: 0.1, ReorderRate: -1, SkewedDevices: 3, Skew: 48 * time.Hour,
	}}
	err := bad.Validate()
	for _, want := range []string{"devices", "interval", "ticks", "duplicate rate", "reorder rate", "gap ticks", "skewed devices", "skew:"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %q", err, want)
		}
	}
	if _, err := New(bad); err == nil {
		t.Fatal("New accepted an invalid config")
	}
}

func TestFleetFileRoundTripIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sim", "fleet.json")
	org, dev := uuid.New(), uuid.New()
	f := Fleet{OrgSlug: "nordic-pharma", Devices: []FleetDevice{{
		DeviceID: dev.String(), Serial: "SIM-0001", Username: "device-" + dev.String(), ClientID: "device-" + dev.String(),
		Password: "secret", ReadingsTopic: broker.ReadingsTopic(org, dev),
	}}}
	if err := WriteFleet(path, f); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", info.Mode(), err)
	}
	got, err := ReadFleet(path)
	if err != nil || !reflect.DeepEqual(got, f) {
		t.Fatalf("got %+v, %v", got, err)
	}

	f.Devices[0].ReadingsTopic = broker.StatusTopic(org, dev)
	_ = WriteFleet(path, f)
	if _, err := ReadFleet(path); err == nil {
		t.Fatal("a fleet without readings topics must be refused")
	}
}
