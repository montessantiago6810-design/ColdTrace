package cases

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"
)

// Every way of writing the same content differently, with the hash
// recomputed, is refused: only the encoder's own bytes verify.
func TestVerifyRefusesEquivalentRewrites(t *testing.T) {
	raw, digest, err := EncodeSnapshot(sample())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`<b>`)) || !bytes.Contains(raw, []byte(`2–8 °C`)) {
		t.Fatalf("encoder escaped text: %s", raw)
	}
	rewrites := map[string]func([]byte) []byte{
		"HTML-escaped text": func(b []byte) []byte {
			return bytes.ReplaceAll(b, []byte("<b>"), []byte(`\u003cb\u003e`))
		},
		"non-ASCII as \\u escape": func(b []byte) []byte {
			return bytes.Replace(b, []byte("°"), []byte(`\u00b0`), 1)
		},
		"time with +00:00 instead of Z": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`T09:30:00.123456Z"`), []byte(`T09:30:00.123456+00:00"`), 1)
		},
		"time in another zone": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"capturedAt":"2026-12-02T09:30:00.123456Z"`), []byte(`"capturedAt":"2026-12-02T10:30:00.123456+01:00"`), 1)
		},
		"number with an exponent": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"tempCMilli":5000`), []byte(`"tempCMilli":5e3`), 1)
		},
		"trailing newline":   func(b []byte) []byte { return append(b, '\n') },
		"leading whitespace": func(b []byte) []byte { return append([]byte(" "), b...) },
		"duplicate key, last wins": func(b []byte) []byte {
			return append([]byte(`{"title":"forged",`), b[1:]...)
		},
		"empty list written as null": func(b []byte) []byte {
			s := sample()
			s.Alerts = nil
			again, _, _ := EncodeSnapshot(s)
			return bytes.Replace(again, []byte(`"alerts":[]`), []byte(`"alerts":null`), 1)
		},
		"second JSON value appended": func(b []byte) []byte { return append(b, []byte(`{}`)...) },
	}
	for name, rewrite := range rewrites {
		b := rewrite(bytes.Clone(raw))
		if bytes.Equal(b, raw) {
			t.Errorf("%s: rewrite changed nothing", name)
			continue
		}
		if _, err := Verify(b, Digest(b)); !errors.Is(err, ErrTampered) {
			t.Errorf("%s: err = %v, want ErrTampered", name, err)
		}
	}
	// The stored hash is lower-case hex, as the database CHECK writes it.
	if _, err := Verify(raw, strings.ToUpper(digest)); !errors.Is(err, ErrTampered) {
		t.Errorf("upper-case hash accepted: %v", err)
	}
	if _, err := Verify(nil, Digest(nil)); !errors.Is(err, ErrTampered) {
		t.Errorf("empty snapshot accepted: %v", err)
	}
}

// Whatever the evidence, encoding then verifying gives back the same
// content in UTC, and changing any one reading changes the hash.
func TestEncodeVerifyRoundTripProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		zone := time.FixedZone("z", rapid.IntRange(-12*60, 14*60).Draw(t, "offsetMin")*60)
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).
			Add(time.Duration(rapid.Int64Range(0, 365*24*3600).Draw(t, "baseSec")) * time.Second).
			Add(time.Duration(rapid.IntRange(0, 999_999).Draw(t, "us")) * time.Microsecond).In(zone)
		text := rapid.StringMatching(`[ -~<>&"'\\éñ°–→\x{1F9CA}]{0,40}`)
		n := rapid.IntRange(0, 30).Draw(t, "readings")
		readings := make([]SnapshotReading, n)
		for i := range readings {
			var door *bool
			if v := rapid.IntRange(0, 2).Draw(t, "door"); v > 0 {
				b := v == 2
				door = &b
			}
			readings[i] = SnapshotReading{
				MeasuredAt: base.Add(time.Duration(i) * time.Minute), Seq: int64(i),
				TempCMilli: rapid.Int32Range(-80_000, 60_000).Draw(t, "temp"), DoorOpen: door,
			}
		}
		s := Snapshot{
			Format: SnapshotFormat, CaseID: uuid.New(), OrgID: uuid.New(), Reference: Reference(rapid.Int32Range(1, 999_999).Draw(t, "n")),
			Title: text.Draw(t, "title"), CapturedAt: base.Add(time.Hour), CapturedBy: uuid.New(),
			Shipment: SnapshotShipment{Reference: text.Draw(t, "shipment"), Status: "in_transit", PlannedStart: base, PlannedEnd: base.Add(time.Hour)},
			Profile:  SnapshotProfile{Name: text.Draw(t, "profile"), MinCMilli: 2000, MaxCMilli: 8000},
			Assignments: []SnapshotAssignment{{
				DeviceName: text.Draw(t, "device"), From: base, Readings: readings,
			}},
		}
		raw, digest, err := EncodeSnapshot(s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Verify(raw, digest)
		if err != nil {
			t.Fatalf("own bytes refused: %v\n%s", err, raw)
		}
		if got.Title != s.Title || got.Shipment.Reference != s.Shipment.Reference || got.ReadingCount() != n ||
			!got.CapturedAt.Equal(s.CapturedAt) || got.CapturedAt.Location() != time.UTC {
			t.Fatalf("round trip changed the content: %+v", got)
		}
		for i, r := range got.Assignments[0].Readings {
			if !r.MeasuredAt.Equal(readings[i].MeasuredAt) || r.TempCMilli != readings[i].TempCMilli ||
				(r.DoorOpen == nil) != (readings[i].DoorOpen == nil) {
				t.Fatalf("reading %d: %+v, want %+v", i, r, readings[i])
			}
		}
		// Re-encoding what was decoded gives the same bytes.
		again, againDigest, _ := EncodeSnapshot(got)
		if !bytes.Equal(again, raw) || againDigest != digest {
			t.Fatal("decoded snapshot encodes differently")
		}
		if n > 0 {
			i := rapid.IntRange(0, n-1).Draw(t, "edit")
			s.Assignments[0].Readings[i].TempCMilli++
			if _, d, _ := EncodeSnapshot(s); d == digest {
				t.Fatal("edited reading kept the hash")
			}
		}
	})
}
