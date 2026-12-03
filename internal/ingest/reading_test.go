package ingest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	orgID    = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	deviceID = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	received = time.Date(2027, 3, 4, 14, 5, 2, 0, time.UTC)
)

func TestDecodeSpecExample(t *testing.T) {
	body := `{"seq": 18234, "measuredAt": "2027-03-04T14:05:00Z", "tempCMilli": 8420, "doorOpen": true, "batteryPct": 71}`
	r, err := Decode(orgID, deviceID, []byte(body), received, SourceMQTT)
	if err != nil {
		t.Fatal(err)
	}
	if r.OrgID != orgID || r.DeviceID != deviceID || r.Seq != 18234 || r.TempCMilli != 8420 ||
		!r.MeasuredAt.Equal(time.Date(2027, 3, 4, 14, 5, 0, 0, time.UTC)) || !r.ReceivedAt.Equal(received) ||
		r.DoorOpen == nil || !*r.DoorOpen || r.BatteryPct == nil || *r.BatteryPct != 71 || r.Source != SourceMQTT {
		t.Fatalf("reading %+v", r)
	}
}

func TestDecodeOptionalFieldsAndTimeNormalization(t *testing.T) {
	body := `{"seq":0,"measuredAt":"2027-03-04T16:05:00.123456789+02:00","tempCMilli":-25000}`
	r, err := Decode(orgID, deviceID, []byte(body), received, SourceMQTT)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2027, 3, 4, 14, 5, 0, 123456000, time.UTC)
	if !r.MeasuredAt.Equal(want) || r.MeasuredAt.Location() != time.UTC {
		t.Fatalf("measuredAt %v, want %v (UTC, microseconds)", r.MeasuredAt, want)
	}
	if r.DoorOpen != nil || r.BatteryPct != nil {
		t.Fatalf("optional fields %+v", r)
	}
}

func TestDecodeRejects(t *testing.T) {
	cases := []struct {
		name, body, code, field string
	}{
		{"empty", ``, CodeMalformed, ""},
		{"not json", `seq=1`, CodeMalformed, ""},
		{"array", `[1,2]`, CodeOutOfRange, ""},
		{"trailing data", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}{}`, CodeMalformed, ""},
		{"unknown field", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"orgId":"x"}`, CodeMalformed, "orgId"},
		{"missing seq", `{"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMissingField, "seq"},
		{"null seq", `{"seq":null,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeMissingField, "seq"},
		{"missing time", `{"seq":1,"tempCMilli":1}`, CodeMissingField, "measuredAt"},
		{"missing temp", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z"}`, CodeMissingField, "tempCMilli"},
		{"negative seq", `{"seq":-1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeOutOfRange, "seq"},
		{"fractional temp", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":8.4}`, CodeOutOfRange, "tempCMilli"},
		{"temp as string", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":"8420"}`, CodeOutOfRange, "tempCMilli"},
		{"temp overflow", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":99999999999}`, CodeOutOfRange, "tempCMilli"},
		{"temp too hot", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":100001}`, CodeOutOfRange, "tempCMilli"},
		{"temp too cold", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":-100001}`, CodeOutOfRange, "tempCMilli"},
		{"seq exponent", `{"seq":1e3,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}`, CodeOutOfRange, "seq"},
		{"battery over 100", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"batteryPct":101}`, CodeOutOfRange, "batteryPct"},
		{"door as number", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"doorOpen":1}`, CodeOutOfRange, "doorOpen"},
		{"no offset", `{"seq":1,"measuredAt":"2027-03-04T14:05:00","tempCMilli":1}`, CodeInvalidTime, "measuredAt"},
		{"unix time", `{"seq":1,"measuredAt":"1804251900","tempCMilli":1}`, CodeInvalidTime, "measuredAt"},
		{"far future", `{"seq":1,"measuredAt":"2027-03-05T14:05:03Z","tempCMilli":1}`, CodeOutOfRange, "measuredAt"},
		{"too old for live", `{"seq":1,"measuredAt":"2027-02-01T14:05:00Z","tempCMilli":1}`, CodeOutOfRange, "measuredAt"},
		{"too large", `{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1}` + strings.Repeat(" ", MaxPayloadBytes), CodeTooLarge, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(orgID, deviceID, []byte(tc.body), received, SourceMQTT)
			var pe *PayloadError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want PayloadError", err)
			}
			if pe.Code != tc.code || (tc.field != "" && pe.Field != tc.field) {
				t.Fatalf("got %s/%s, want %s/%s", pe.Code, pe.Field, tc.code, tc.field)
			}
		})
	}
}

func TestDecodeBoundaries(t *testing.T) {
	ok := []string{
		`{"seq":9223372036854775807,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":100000,"batteryPct":0}`,
		`{"seq":1,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":-100000,"batteryPct":100}`,
		// Skewed clocks up to MaxFutureSkew are stored; the evaluator flags them.
		`{"seq":1,"measuredAt":"2027-03-05T14:05:02Z","tempCMilli":1}`,
	}
	for _, body := range ok {
		if _, err := Decode(orgID, deviceID, []byte(body), received, SourceMQTT); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
	// Backfill may carry data older than the live limit.
	old := `{"seq":1,"measuredAt":"2027-01-01T00:00:00Z","tempCMilli":1}`
	if _, err := Decode(orgID, deviceID, []byte(old), received, SourceBackfill); err != nil {
		t.Errorf("backfill of old data: %v", err)
	}
}
