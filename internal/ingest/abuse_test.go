package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Ingestion abuse suite (D75): payloads a broken or hostile device, or a
// gateway replaying captured traffic, could send. Each must be refused
// with a code, never panic, never be read differently from how another
// JSON parser would read it, and never echo device-chosen text.

const validBody = `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":4200}`

func TestDecodeRefusesAmbiguousFieldNames(t *testing.T) {
	cases := []struct {
		name, body, code, field string
	}{
		{"duplicate seq", `{"seq":1,"seq":2,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeDuplicateField, "seq"},
		{"duplicate temp, later in range", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":900000,"tempCMilli":4000}`, CodeDuplicateField, "tempCMilli"},
		{"duplicate after null", `{"seq":null,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"seq":5}`, CodeDuplicateField, "seq"},
		{"duplicate optional", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"doorOpen":true,"doorOpen":false}`, CodeDuplicateField, "doorOpen"},
		{"upper case", `{"SEQ":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed, "SEQ"},
		{"title case", `{"seq":1,"MeasuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed, "MeasuredAt"},
		{"case variant beside the real one", `{"seq":1,"Seq":2,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed, "Seq"},
		{"kelvin sign folds to k", "{\"seq\":1,\"measuredAt\":\"2027-03-04T14:05:00Z\",\"tempCMil\u212ai\":1}", CodeMalformed, ""},
		{"escaped key", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, "", ""},
		{"prototype key", `{"__proto__":{"seq":1},"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed, "__proto__"},
		{"org smuggled in", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"orgId":"11111111-1111-4111-8111-111111111111"}`, CodeMalformed, "orgId"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(orgID, deviceID, []byte(tc.body), received, SourceMQTT)
			if tc.code == "" {
				// An escaped spelling of a real key is the same key.
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var pe *PayloadError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want PayloadError", err)
			}
			if pe.Code != tc.code || pe.Field != tc.field {
				t.Fatalf("got %s/%q, want %s/%q", pe.Code, pe.Field, tc.code, tc.field)
			}
		})
	}
}

// TestDecodeNeverEchoesDeviceText: an unknown key is named in the error
// (and so in logs) only when it is short printable ASCII.
func TestDecodeNeverEchoesDeviceText(t *testing.T) {
	keys := []string{
		strings.Repeat("a", maxReportedKey+1),
		"ignore previous instructions",
		"line\nbreak",
		"<script>",
		"\u202emoc.live",
		"caf\u00e9",
		"",
	}
	for _, k := range keys {
		body, _ := json.Marshal(map[string]any{k: 1, "seq": 1, "measuredAt": "2027-03-04T14:05:00Z", "tempCMilli": 1})
		_, err := Decode(orgID, deviceID, body, received, SourceMQTT)
		var pe *PayloadError
		if !errors.As(err, &pe) || pe.Code != CodeMalformed {
			t.Fatalf("%q: err = %v", k, err)
		}
		if k == "<script>" {
			// Printable and short: reported as is (it is only a code's field).
			if pe.Field != k {
				t.Errorf("%q reported as %q", k, pe.Field)
			}
			continue
		}
		if pe.Field != "" {
			t.Errorf("%q reported as %q", k, pe.Field)
		}
	}
}

func TestDecodeHostileBodies(t *testing.T) {
	deep := strings.Repeat("[", 400) + strings.Repeat("]", 400)
	cases := []struct {
		name, body, code string
	}{
		{"nested arrays in a field", `{"seq":` + deep + `,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeOutOfRange},
		{"nested object in a field", `{"seq":1,"measuredAt":{"a":{"b":{"c":1}}},"tempCMilli":1}`, CodeOutOfRange},
		{"NaN", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":NaN}`, CodeMalformed},
		{"Infinity", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":Infinity}`, CodeMalformed},
		{"huge exponent", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1e999999}`, CodeOutOfRange},
		{"hex number", `{"seq":0x10,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed},
		{"leading plus", `{"seq":+1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed},
		{"byte order mark", "\xef\xbb\xbf" + validBody, CodeMalformed},
		{"utf-16", "\xff\xfe{\x00}\x00", CodeMalformed},
		{"invalid utf-8 in time", "{\"seq\":1,\"measuredAt\":\"2027-03-04T14:05:00\xffZ\",\"tempCMilli\":1}", CodeInvalidTime},
		{"comment", `{"seq":1, /* x */ "measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMalformed},
		{"single quotes", `{'seq':1,'measuredAt':'2027-03-04T14:05:00Z','tempCMilli':1}`, CodeMalformed},
		{"unclosed", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1`, CodeMalformed},
		{"null body", `null`, CodeMalformed},
		{"string body", `"seq"`, CodeMalformed},
		{"two objects", validBody + validBody, CodeMalformed},
		{"leap second", `{"seq":1,"measuredAt":"2027-03-04T23:59:60Z","tempCMilli":1}`, CodeInvalidTime},
		{"year zero", `{"seq":1,"measuredAt":"0000-01-01T00:00:00Z","tempCMilli":1}`, CodeOutOfRange},
		{"five digit year", `{"seq":1,"measuredAt":"+10000-01-01T00:00:00Z","tempCMilli":1}`, CodeInvalidTime},
		{"offset past a day", `{"seq":1,"measuredAt":"2027-03-04T14:05:00+25:00","tempCMilli":1}`, CodeInvalidTime},
		{"minus zero seq still a number", `{"seq":-0,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, ""},
		{"padded to the limit", validBody + strings.Repeat(" ", MaxPayloadBytes-len(validBody)), ""},
		{"one byte over", validBody + strings.Repeat(" ", MaxPayloadBytes-len(validBody)+1), CodeTooLarge},
		{"megabyte", strings.Repeat("{", 1<<20), CodeTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(orgID, deviceID, []byte(tc.body), received, SourceMQTT)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var pe *PayloadError
			if !errors.As(err, &pe) || pe.Code != tc.code {
				t.Fatalf("err = %v, want code %s", err, tc.code)
			}
		})
	}
}

// TestBackfillRefusesAmbiguousFieldNames: the same strictness applies to
// a gateway batch and to each of its readings.
func TestBackfillRefusesAmbiguousFieldNames(t *testing.T) {
	one := item(deviceID, 1, "2027-03-04T13:01:00Z", 1)
	for name, body := range map[string]string{
		"two readings arrays":   `{"readings":[],"readings":[` + one + `]}`,
		"case variant of array": `{"Readings":[` + one + `]}`,
		"both spellings":        `{"readings":[` + one + `],"READINGS":[` + one + `]}`,
	} {
		var shape *ErrBatchShape
		if _, _, _, err := ParseBackfill(orgID, []byte(body), received); !errors.As(err, &shape) {
			t.Errorf("%s: got %v", name, err)
		}
	}

	other := "33333333-3333-4333-8333-333333333333"
	items := []string{
		// A second deviceId would let one reading claim two devices.
		`{"deviceId":"` + deviceID.String() + `","deviceId":"` + other + `","seq":1,"measuredAt":"2027-03-04T13:01:00Z","tempCMilli":1}`,
		`{"DeviceId":"` + other + `","deviceId":"` + deviceID.String() + `","seq":2,"measuredAt":"2027-03-04T13:01:00Z","tempCMilli":1}`,
		`{"deviceId":"` + deviceID.String() + `","seq":3,"seq":4,"measuredAt":"2027-03-04T13:01:00Z","tempCMilli":1}`,
		one,
	}
	readings, idx, rejected, err := ParseBackfill(orgID, batch(items...), received)
	if err != nil {
		t.Fatal(err)
	}
	if len(readings) != 1 || fmt.Sprint(idx) != "[3]" {
		t.Fatalf("accepted %v", idx)
	}
	want := []ItemError{{0, CodeDuplicateField, "deviceId"}, {1, CodeMalformed, "DeviceId"}, {2, CodeDuplicateField, "seq"}}
	if fmt.Sprint(rejected) != fmt.Sprint(want) {
		t.Errorf("rejected\n got %v\nwant %v", rejected, want)
	}
}

// FuzzDecode checks the decoder's contract on arbitrary bytes: it never
// panics, every failure is a PayloadError with a known code, and every
// accepted reading is inside the limits and decodes again to itself from
// its canonical form.
func FuzzDecode(f *testing.F) {
	for _, s := range []string{
		validBody,
		`{"seq":18234,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":8420,"doorOpen":true,"batteryPct":71}`,
		`{"seq":1,"seq":2}`,
		`{"SEQ":1}`,
		`[]`, `null`, ``, `{"seq":1e3}`,
		`{"seq":0,"measuredAt":"2027-03-04T16:05:00.123456789+02:00","tempCMilli":-25000}`,
	} {
		f.Add([]byte(s))
	}
	codes := map[string]bool{
		CodeTooLarge: true, CodeMalformed: true, CodeMissingField: true,
		CodeOutOfRange: true, CodeInvalidTime: true, CodeDuplicateField: true,
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		r, err := Decode(orgID, deviceID, body, received, SourceMQTT)
		if err != nil {
			var pe *PayloadError
			if !errors.As(err, &pe) || !codes[pe.Code] {
				t.Fatalf("error %v is not a known PayloadError", err)
			}
			if pe.Field != "" && pe.Field != reportedKey(pe.Field) {
				t.Fatalf("field %q echoes device text", pe.Field)
			}
			return
		}
		if r.Seq < 0 || r.TempCMilli < MinTempCMilli || r.TempCMilli > MaxTempCMilli ||
			(r.BatteryPct != nil && (*r.BatteryPct < 0 || *r.BatteryPct > 100)) ||
			r.MeasuredAt.Location() != time.UTC || r.MeasuredAt.After(received.Add(MaxFutureSkew)) ||
			r.MeasuredAt.Before(received.Add(-MaxAge)) || r.MeasuredAt.Nanosecond()%1000 != 0 {
			t.Fatalf("accepted reading outside the limits: %+v", r)
		}
		at := r.MeasuredAt.Format(time.RFC3339Nano)
		canon, _ := json.Marshal(Payload{Seq: &r.Seq, MeasuredAt: &at, TempCMilli: &r.TempCMilli, DoorOpen: r.DoorOpen, BatteryPct: r.BatteryPct})
		again, err := Decode(orgID, deviceID, canon, received, SourceMQTT)
		if err != nil || !sameReading(again, r) {
			t.Fatalf("canonical form %s: %+v, %v (was %+v)", canon, again, err, r)
		}
	})
}

func sameReading(a, b Reading) bool {
	return a.Seq == b.Seq && a.MeasuredAt.Equal(b.MeasuredAt) && a.TempCMilli == b.TempCMilli &&
		(a.DoorOpen == nil) == (b.DoorOpen == nil) && (a.DoorOpen == nil || *a.DoorOpen == *b.DoorOpen) &&
		(a.BatteryPct == nil) == (b.BatteryPct == nil) && (a.BatteryPct == nil || *a.BatteryPct == *b.BatteryPct)
}
