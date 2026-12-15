package cases

import (
	"bytes"
	"encoding/csv"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/mkt"
)

// reportDetail is a verified case: profile 2–8 °C, one sensor reading
// every minute from 08:00 (5.0, 9.0, 9.5, 5.0, 1.0, 5.0 °C), captured
// at 08:00 + capture.
func reportDetail(t *testing.T, capture time.Duration, mktLimit *int32) Detail {
	t.Helper()
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	temps := []int32{5000, 9000, 9500, 5000, 1000, 5000}
	readings := make([]SnapshotReading, len(temps))
	for i, c := range temps {
		readings[i] = SnapshotReading{MeasuredAt: start.Add(time.Duration(i) * time.Minute), Seq: int64(i + 1), TempCMilli: c}
	}
	open := true
	readings[2].DoorOpen = &open
	snap := Snapshot{
		Format: SnapshotFormat, CaseID: uuid.New(), OrgID: uuid.New(), Reference: "CASE-000003",
		Title: "=HYPERLINK(\"http://x\")", CapturedAt: start.Add(capture), CapturedBy: uuid.New(),
		Shipment: SnapshotShipment{Reference: "SHP-3", Status: "delivered", PlannedStart: start, PlannedEnd: start.Add(time.Hour), ActualStart: &start},
		Profile: SnapshotProfile{Code: "CHILLED", Name: "Chilled", Version: 2, MinCMilli: 2000, MaxCMilli: 8000,
			MaxExcursionMin: 30, MaxCumulativeMin: 60, MKTLimitCMilli: mktLimit, ActivationEnergyJPerMol: 83144},
		Assignments: []SnapshotAssignment{{
			ID: uuid.New(), DeviceID: uuid.New(), DeviceSerial: "SN-7", DeviceName: "+rear door", From: start, Readings: readings,
			Evaluation: &SnapshotEvaluation{ID: 1, GapThresholdMin: 3},
		}},
	}
	raw, digest, err := EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	d := verify(Stored{Snapshot: raw, Case: Case{ID: snap.CaseID, Number: 3, Title: snap.Title, SnapshotSHA256: digest}})
	if !d.Verified {
		t.Fatal("sample snapshot does not verify")
	}
	return d
}

func TestReportTimeOutOfRangeAndMKT(t *testing.T) {
	limit := int32(25000)
	r, err := BuildReport(reportDetail(t, 6*time.Minute, &limit), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := r.Sensors[0]
	// Sample and hold: high 08:01–08:03, low 08:04–08:05, no gaps.
	if !s.Evaluated || s.Readings != 6 || s.AboveMs != 120_000 || s.BelowMs != 60_000 || s.OutOfRangeMs() != 180_000 ||
		s.MaxPossibleOutMs != 180_000 || s.GapMs != 0 || *s.MinCMilli != 1000 || *s.MaxCMilli != 9500 {
		t.Fatalf("sensor %+v", s)
	}
	// Each reading holds one minute.
	want, err := mkt.Celsius([]mkt.Sample{{TempCMilli: 5000, Weight: time.Minute}, {TempCMilli: 9000, Weight: time.Minute},
		{TempCMilli: 9500, Weight: time.Minute}, {TempCMilli: 5000, Weight: time.Minute}, {TempCMilli: 1000, Weight: time.Minute},
		{TempCMilli: 5000, Weight: time.Minute}}, 83144)
	if err != nil {
		t.Fatal(err)
	}
	if s.MKTCMilli == nil || *s.MKTCMilli != mkt.RoundMilli(want) || s.MKTResult != "within_limit" {
		t.Fatalf("MKT %v (%s), want %d", s.MKTCMilli, s.MKTResult, mkt.RoundMilli(want))
	}

	// Without an MKT limit the value is the same and labeled no_limit;
	// no R-MKT result is listed.
	r2, err := BuildReport(reportDetail(t, 6*time.Minute, nil), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s2 := r2.Sensors[0]
	if s2.MKTResult != MKTNoLimit || s2.MKTCMilli == nil || *s2.MKTCMilli != *s.MKTCMilli {
		t.Fatalf("no-limit MKT %v (%s)", s2.MKTCMilli, s2.MKTResult)
	}
	for _, res := range s2.Results {
		if res.RuleID == "R-MKT" {
			t.Fatal("R-MKT listed without a limit")
		}
	}
}

func TestReportGapsMakeMKTIndeterminate(t *testing.T) {
	limit := int32(25000)
	r, err := BuildReport(reportDetail(t, 10*time.Minute, &limit), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s := r.Sensors[0]
	// The last reading (08:05) is followed by 5 silent minutes > 3 min.
	if s.GapMs != 300_000 || s.MKTResult != "indeterminate" {
		t.Fatalf("gap %d ms, MKT %s", s.GapMs, s.MKTResult)
	}
}

func TestReportRefusesUnverifiedSnapshot(t *testing.T) {
	d := reportDetail(t, 6*time.Minute, nil)
	d.Verified = false
	if _, err := BuildReport(d, nil, time.Now()); !errors.Is(err, ErrSnapshotUnverified) {
		t.Fatalf("err = %v", err)
	}
}

func readBlocks(t *testing.T, b []byte) [][][]string {
	t.Helper()
	var out [][][]string
	for _, block := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n\n") {
		rec, err := csv.NewReader(strings.NewReader(block)).ReadAll()
		if err != nil {
			t.Fatalf("block %q: %v", block, err)
		}
		out = append(out, rec)
	}
	return out
}

func TestWriteReportCSV(t *testing.T) {
	limit := int32(25000)
	d := reportDetail(t, 6*time.Minute, &limit)
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	disp := &Disposition{ID: uuid.New(), CaseID: d.ID, Decision: DecisionQuarantine, Rationale: "-hold, see \"CAPA\"\nline 2",
		SnapshotSHA256: d.SnapshotSHA256, DecidedByName: "@qa", DecidedAt: at, ReauthenticatedAt: at}
	disp.RecordSHA256 = Digest(disp.RecordBytes())
	r, err := BuildReport(d, disp, at)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteReportCSV(&buf, r); err != nil {
		t.Fatal(err)
	}
	blocks := readBlocks(t, buf.Bytes())
	if len(blocks) != 4 {
		t.Fatalf("%d blocks:\n%s", len(blocks), buf.String())
	}
	summary := map[string]string{}
	for _, row := range blocks[0][1:] {
		summary[row[0]+"."+row[1]] = row[2]
	}
	for k, want := range map[string]string{
		"report.format": ReportFormat, "case.reference": "CASE-000003", "case.title": "'=HYPERLINK(\"http://x\")",
		"case.snapshot_sha256": d.SnapshotSHA256, "profile.min_c": "2.000", "profile.mkt_limit_c": "25.000",
		"disposition.decision": "quarantine", "disposition.rationale": "'-hold, see \"CAPA\"\nline 2",
		"disposition.decided_by": "'@qa", "disposition.record_intact": "true", "report.generated_at": "2026-12-15T09:00:00Z",
	} {
		if summary[k] != want {
			t.Errorf("%s = %q, want %q", k, summary[k], want)
		}
	}
	sensors := blocks[1]
	if len(sensors) != 2 || sensors[1][1] != "'+rear door" || sensors[1][8] != "120.000" || sensors[1][9] != "60.000" ||
		sensors[1][10] != "180.000" || sensors[1][6] != "1.000" || sensors[1][7] != "9.500" || sensors[1][14] != "within_limit" {
		t.Fatalf("sensors %q", sensors)
	}
	if blocks[2][0][1] != "rule_id" || len(blocks[2]) < 2 {
		t.Fatalf("results %q", blocks[2])
	}
	readings := blocks[3]
	if len(readings) != 7 || readings[2][3] != "9.000" || readings[2][5] != "high" || readings[3][4] != "true" ||
		readings[5][5] != "low" || readings[1][5] != "in" {
		t.Fatalf("readings %q", readings)
	}

	// A pending case says so.
	r.Disposition = nil
	buf.Reset()
	if err := WriteReportCSV(&buf, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "disposition,decision,pending\n") {
		t.Fatal("no pending disposition row")
	}
}

func TestMilli(t *testing.T) {
	for v, want := range map[int64]string{0: "0.000", 5: "0.005", -2500: "-2.500", 120000: "120.000", -999: "-0.999"} {
		if got := milli(v); got != want {
			t.Errorf("milli(%d) = %q, want %q", v, got, want)
		}
	}
}
