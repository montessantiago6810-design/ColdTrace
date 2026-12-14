package cases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

func sample() Snapshot {
	madrid := time.FixedZone("CET", 3600)
	open := true
	alert := uuid.MustParse("00000000-0000-4000-8000-0000000000a1")
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, madrid)
	return Snapshot{
		Format:     SnapshotFormat,
		CaseID:     uuid.MustParse("00000000-0000-4000-8000-000000000001"),
		OrgID:      uuid.MustParse("00000000-0000-4000-8000-000000000002"),
		Reference:  "CASE-000007",
		AlertID:    &alert,
		Title:      `Excursion <b>"leg 2"</b> & door`,
		CapturedAt: time.Date(2026, 12, 2, 10, 30, 0, 123456000, madrid),
		CapturedBy: uuid.MustParse("00000000-0000-4000-8000-000000000003"),
		Shipment:   SnapshotShipment{Reference: "SHP-1", Status: "in_transit", PlannedStart: start, PlannedEnd: start.Add(48 * time.Hour), ActualStart: &start, Version: 2},
		Profile:    SnapshotProfile{Code: "CHILLED", Name: "Chilled 2–8 °C", Version: 3, MinCMilli: 2000, MaxCMilli: 8000, MaxExcursionMin: 30},
		Assignments: []SnapshotAssignment{{
			DeviceSerial: "SN-1", DeviceName: "Rear", From: start,
			Readings: []SnapshotReading{
				{MeasuredAt: start, Seq: 1, TempCMilli: 5000},
				{MeasuredAt: start.Add(time.Minute), Seq: 2, TempCMilli: 9100, DoorOpen: &open},
			},
			Evaluation: &SnapshotEvaluation{ID: 42, GapThresholdMin: 15, Result: rules.Evaluation{
				EngineVersion: rules.EngineVersion, WindowStart: start, WindowEnd: start.Add(time.Hour), Readings: 2,
				Gaps: []rules.Gap{{Kind: rules.GapKind("trailing"), From: start.Add(time.Minute), To: start.Add(time.Hour), DurationMs: 3540000}},
			}},
		}},
		Alerts: []SnapshotAlert{{ID: alert, RuleID: "R-EXC-DUR-30", Rule: "excursion_duration", Direction: "high",
			EpisodeStart: start.Add(time.Minute), EpisodeEnd: start.Add(time.Hour), Status: "open", OpenedAt: start.Add(time.Hour)}},
	}
}

func TestEncodeIsStableAndUTC(t *testing.T) {
	a, ha, err := EncodeSnapshot(sample())
	if err != nil {
		t.Fatal(err)
	}
	b, hb, _ := EncodeSnapshot(sample())
	if !bytes.Equal(a, b) || ha != hb || ha != Digest(a) || len(ha) != 64 {
		t.Fatal("encoding is not deterministic")
	}
	// Same instants written in another zone give the same bytes.
	s := sample()
	s.CapturedAt = s.CapturedAt.UTC()
	s.Shipment.PlannedStart = s.Shipment.PlannedStart.In(time.FixedZone("X", -5*3600))
	if c, _, _ := EncodeSnapshot(s); !bytes.Equal(a, c) {
		t.Fatal("bytes depend on the time zone of the inputs")
	}
	str := string(a)
	if !strings.Contains(str, `"capturedAt":"2026-12-02T09:30:00.123456Z"`) || strings.Contains(str, "+01:00") ||
		!strings.Contains(str, `"windowStart":"2026-12-01T08:00:00Z"`) {
		t.Fatalf("times not in UTC: %s", str)
	}
	// HTML is not escaped, so the bytes match what a user typed.
	if !strings.Contains(str, `<b>\"leg 2\"</b> & door`) || bytes.HasSuffix(a, []byte("\n")) {
		t.Fatalf("title encoding: %s", str)
	}
	if !strings.Contains(str, `"assignments":[{`) || !strings.Contains(str, `"doorOpen":null`) {
		t.Fatalf("unexpected layout: %s", str)
	}
	// Empty lists are written as [] (never null).
	empty := sample()
	empty.Assignments, empty.Alerts = nil, nil
	e, _, _ := EncodeSnapshot(empty)
	if !strings.Contains(string(e), `"assignments":[],"alerts":[]`) {
		t.Fatalf("empty lists: %s", e)
	}
	bad := sample()
	bad.Format = "coldtrace-case-snapshot/0"
	if _, _, err := EncodeSnapshot(bad); err == nil {
		t.Fatal("unknown format encoded")
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	raw, digest, _ := EncodeSnapshot(sample())
	got, err := Verify(raw, digest)
	if err != nil || got.ReadingCount() != 2 || got.Reference != "CASE-000007" {
		t.Fatalf("verify untouched: %v", err)
	}

	edits := map[string]func([]byte) ([]byte, string){
		"reading changed, hash kept": func(b []byte) ([]byte, string) {
			return bytes.Replace(b, []byte(`"tempCMilli":9100`), []byte(`"tempCMilli":7900`), 1), digest
		},
		"reading changed, hash recomputed but bytes re-indented": func(b []byte) ([]byte, string) {
			var buf bytes.Buffer
			_ = json.Indent(&buf, bytes.Replace(b, []byte(`"tempCMilli":9100`), []byte(`"tempCMilli":7900`), 1), "", " ")
			return buf.Bytes(), Digest(buf.Bytes())
		},
		"reading deleted, hash recomputed but keys reordered": func(b []byte) ([]byte, string) {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			out, _ := json.Marshal(m) // map keys sorted: not the snapshot's field order
			return out, Digest(out)
		},
		"extra field smuggled in": func(b []byte) ([]byte, string) {
			out := append([]byte(`{"approved":true,`), b[1:]...)
			return out, Digest(out)
		},
		"other format name": func(b []byte) ([]byte, string) {
			out := bytes.Replace(b, []byte(SnapshotFormat), []byte("coldtrace-case-snapshot/9"), 1)
			return out, Digest(out)
		},
		"truncated": func(b []byte) ([]byte, string) { return b[:len(b)/2], digest },
		"hash of other bytes": func(b []byte) ([]byte, string) {
			return b, strings.Repeat("0", 64)
		},
	}
	for name, edit := range edits {
		b, h := edit(bytes.Clone(raw))
		if _, err := Verify(b, h); !errors.Is(err, ErrTampered) {
			t.Errorf("%s: err = %v, want ErrTampered", name, err)
		}
	}
}

type memStore struct {
	created CreateParams
	stored  Stored
}

func (m *memStore) Create(_ context.Context, p CreateParams) (Stored, error) {
	m.created = p
	s := sample()
	s.CaseID, s.Title, s.CapturedAt = p.ID, p.Title, p.At
	raw, digest, err := EncodeSnapshot(s)
	m.stored = Stored{Case: Case{ID: p.ID, Title: p.Title, SnapshotSHA256: digest}, Snapshot: raw}
	return m.stored, err
}
func (m *memStore) List(context.Context, ListFilter) ([]Case, error) { return nil, nil }
func (m *memStore) Get(context.Context, uuid.UUID, uuid.UUID) (Stored, error) {
	return m.stored, nil
}

func TestServiceValidatesAndVerifies(t *testing.T) {
	at := time.Date(2026, 12, 11, 9, 0, 0, 123456789, time.UTC)
	st := &memStore{}
	svc := NewService(st, func() time.Time { return at })
	org, by, ship := uuid.New(), uuid.New(), uuid.New()

	bad := []NewCase{
		{ShipmentID: ship},
		{ShipmentID: ship, Title: strings.Repeat("é", MaxTitle+1)},
		{ShipmentID: ship, Title: "a\tb"},
		{ShipmentID: ship, Title: "line sep"},
		{ShipmentID: ship, Title: "ok", Note: "esc\x1b[31m"},
		{Title: "ok"},
		{ShipmentID: ship, Title: "ok", AlertID: &uuid.UUID{}},
	}
	for _, in := range bad {
		var verr *ValidationError
		if _, err := svc.Create(context.Background(), org, by, in); !errors.As(err, &verr) {
			t.Errorf("%+v: err = %v", in, err)
		}
	}

	d, err := svc.Create(context.Background(), org, by, NewCase{ShipmentID: ship, Title: "  Door left open  ", Note: " line one\nline two\t "})
	if err != nil || !d.Verified || d.Decoded.Title != "Door left open" {
		t.Fatalf("create: %+v %v", d, err)
	}
	if st.created.Note != "line one\nline two" || !st.created.At.Equal(at.Truncate(time.Microsecond)) || st.created.ID == uuid.Nil {
		t.Fatalf("params %+v", st.created)
	}
	st.stored.Snapshot = append(st.stored.Snapshot[:len(st.stored.Snapshot)-1], ' ', '}')
	if d, err := svc.Get(context.Background(), org, d.ID); err != nil || d.Verified {
		t.Fatalf("tampered get: verified=%v err=%v", d.Verified, err)
	}
}
