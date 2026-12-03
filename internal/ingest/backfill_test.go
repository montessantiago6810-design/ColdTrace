package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	gatewayID = uuid.MustParse("33333333-3333-4333-8333-333333333333")
	secret    = "gateway-secret-for-tests"
)

func activeGateway() Gateway {
	return Gateway{ID: gatewayID, OrgID: orgID, Key: SigningKey(secret), Active: true, IsGateway: true}
}

func signed(t *testing.T, key [32]byte, id uuid.UUID, ts int64, body []byte) SignedRequest {
	t.Helper()
	req, err := ParseSignedRequest(id.String(), fmt.Sprint(ts), Sign(key, id, ts, body))
	if err != nil {
		t.Fatalf("parse own signature: %v", err)
	}
	return req
}

func TestSignatureAccepted(t *testing.T) {
	body := []byte(`{"readings":[]}`)
	now := received
	for _, skew := range []time.Duration{0, SignatureWindow, -SignatureWindow} {
		ts := now.Add(skew).Unix()
		if err := signed(t, SigningKey(secret), gatewayID, ts, body).Verify(activeGateway(), true, body, now); err != nil {
			t.Errorf("skew %v: %v", skew, err)
		}
	}
}

func TestSignatureRefused(t *testing.T) {
	body := []byte(`{"readings":[{"deviceId":"x"}]}`)
	now := received
	ts := now.Unix()
	key := SigningKey(secret)
	other := uuid.MustParse("44444444-4444-4444-8444-444444444444")

	sensor := activeGateway()
	sensor.IsGateway = false
	revoked := activeGateway()
	revoked.Active = false

	cases := []struct {
		name  string
		req   SignedRequest
		gw    Gateway
		found bool
		body  []byte
	}{
		{"wrong key", signed(t, SigningKey("other-secret"), gatewayID, ts, body), activeGateway(), true, body},
		{"body changed", signed(t, key, gatewayID, ts, body), activeGateway(), true, []byte(`{"readings":[{"deviceId":"y"}]}`)},
		{"signature of another device", signed(t, key, other, ts, body), activeGateway(), true, body},
		{"timestamp too old", signed(t, key, gatewayID, now.Add(-SignatureWindow-time.Second).Unix(), body), activeGateway(), true, body},
		{"timestamp too far ahead", signed(t, key, gatewayID, now.Add(SignatureWindow+time.Second).Unix(), body), activeGateway(), true, body},
		{"unknown device", signed(t, key, gatewayID, ts, body), Gateway{}, false, body},
		{"sensor cannot backfill", signed(t, key, gatewayID, ts, body), sensor, true, body},
		{"revoked gateway", signed(t, key, gatewayID, ts, body), revoked, true, body},
	}
	for _, c := range cases {
		if err := c.req.Verify(c.gw, c.found, c.body, now); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v, want ErrBadSignature", c.name, err)
		}
	}
}

func TestParseSignedRequestRejectsMalformedHeaders(t *testing.T) {
	good := Sign(SigningKey(secret), gatewayID, 1, nil)
	cases := [][3]string{
		{"", "1", good},
		{"not-a-uuid", "1", good},
		{" " + gatewayID.String(), "1", good},
		{gatewayID.String(), "", good},
		{gatewayID.String(), "1.5", good},
		{gatewayID.String(), "-1", good},
		{gatewayID.String(), "1", ""},
		{gatewayID.String(), "1", strings.TrimPrefix(good, "v1=")},
		{gatewayID.String(), "1", "v2=" + strings.TrimPrefix(good, "v1=")},
		{gatewayID.String(), "1", good[:len(good)-2]},
		{gatewayID.String(), "1", good[:len(good)-1] + "z"},
	}
	for _, c := range cases {
		if _, err := ParseSignedRequest(c[0], c[1], c[2]); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%q: got %v", c, err)
		}
	}
}

func item(dev uuid.UUID, seq int64, measured string, temp int) string {
	return fmt.Sprintf(`{"deviceId":%q,"seq":%d,"measuredAt":%q,"tempCMilli":%d}`, dev, seq, measured, temp)
}

func batch(items ...string) []byte {
	return []byte(`{"readings":[` + strings.Join(items, ",") + `]}`)
}

func TestParseBackfillValidatesEachReading(t *testing.T) {
	body := batch(
		item(deviceID, 3, "2027-03-04T13:03:00Z", 4300), // reordered: newest first
		item(deviceID, 1, "2027-03-04T13:01:00+01:00", 4100),
		`{"deviceId":"`+deviceID.String()+`","seq":2,"measuredAt":"2027-03-04T13:02:00Z","tempCMilli":8.5}`,
		`{"seq":4,"measuredAt":"2027-03-04T13:04:00Z","tempCMilli":1}`,
		`{"deviceId":"nope","seq":5,"measuredAt":"2027-03-04T13:05:00Z","tempCMilli":1}`,
		item(deviceID, 6, "2026-12-01T00:00:00Z", 1), // older than 90 days
		item(deviceID, 7, "2027-03-05T14:05:03Z", 1), // more than a day ahead
		item(deviceID, 8, "2027-03-05T14:05:02Z", 1), // skewed but allowed
		`{"deviceId":"`+deviceID.String()+`","seq":9,"measuredAt":"2027-03-04T13:09:00Z","tempCMilli":1,"x":1}`,
		`"just a string"`,
		item(deviceID, 1, "2027-03-04T12:01:00Z", 4100), // same reading again
		`{"deviceId":"`+deviceID.String()+`","seq":10,"measuredAt":"2027-03-04T13:10:00Z","tempCMilli":1,"doorOpen":true,"batteryPct":101}`,
	)
	readings, idx, rejected, err := ParseBackfill(orgID, body, received)
	if err != nil {
		t.Fatal(err)
	}
	wantIdx := []int{0, 1, 7, 10}
	if fmt.Sprint(idx) != fmt.Sprint(wantIdx) || len(readings) != len(wantIdx) {
		t.Fatalf("accepted indexes %v, want %v", idx, wantIdx)
	}
	for _, r := range readings {
		if r.Source != SourceBackfill || r.OrgID != orgID || r.DeviceID != deviceID || !r.ReceivedAt.Equal(received) {
			t.Errorf("reading %+v", r)
		}
	}
	if got := readings[1].MeasuredAt; !got.Equal(time.Date(2027, 3, 4, 12, 1, 0, 0, time.UTC)) || got.Location() != time.UTC {
		t.Errorf("offset not normalized: %v", got)
	}
	want := []ItemError{
		{2, CodeOutOfRange, "tempCMilli"},
		{3, CodeMissingField, "deviceId"},
		{4, CodeUnknownDevice, "deviceId"},
		{5, CodeOutOfRange, "measuredAt"},
		{6, CodeOutOfRange, "measuredAt"},
		{8, CodeMalformed, "x"},
		{9, CodeMalformed, ""},
		{11, CodeOutOfRange, "batteryPct"},
	}
	if fmt.Sprint(rejected) != fmt.Sprint(want) {
		t.Errorf("rejected\n got %v\nwant %v", rejected, want)
	}
}

func TestParseBackfillRefusesBatchShape(t *testing.T) {
	many := make([]string, MaxBackfillReadings+1)
	for i := range many {
		many[i] = "{}"
	}
	cases := map[string]string{
		"not json":        `readings`,
		"array":           `[]`,
		"no readings":     `{}`,
		"empty":           `{"readings":[]}`,
		"unknown field":   `{"readings":[{}],"gateway":"x"}`,
		"trailing":        `{"readings":[{}]} {}`,
		"readings object": `{"readings":{}}`,
		"too many":        `{"readings":[` + strings.Join(many, ",") + `]}`,
	}
	for name, body := range cases {
		var shape *ErrBatchShape
		if _, _, _, err := ParseBackfill(orgID, []byte(body), received); !errors.As(err, &shape) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	ok := `{"readings":[` + strings.Join(many[:MaxBackfillReadings], ",") + `]}`
	if _, _, rej, err := ParseBackfill(orgID, []byte(ok), received); err != nil || len(rej) != MaxBackfillReadings {
		t.Errorf("exactly %d readings: err %v, %d rejected", MaxBackfillReadings, err, len(rej))
	}
}

func TestParseBackfillOversizedItem(t *testing.T) {
	big := `{"deviceId":"` + deviceID.String() + `","seq":1,"measuredAt":"2027-03-04T13:01:00Z","tempCMilli":1` +
		strings.Repeat(" ", MaxPayloadBytes) + `}`
	_, _, rej, err := ParseBackfill(orgID, batch(big), received)
	if err != nil || len(rej) != 1 || rej[0].Code != CodeTooLarge {
		t.Fatalf("got %v %v", rej, err)
	}
}

// fakeBackfillStore is an in-memory BackfillStore over memSink.
type fakeBackfillStore struct {
	*memSink
	active map[uuid.UUID]bool
}

func (f fakeBackfillStore) Gateway(context.Context, uuid.UUID) (Gateway, bool, error) {
	return activeGateway(), true, nil
}

func (f fakeBackfillStore) ActiveDevices(_ context.Context, _ uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		if f.active[id] {
			out[id] = true
		}
	}
	return out, nil
}

func TestStoreBackfillChecksOwnershipAndIsIdempotent(t *testing.T) {
	foreign := uuid.MustParse("55555555-5555-4555-8555-555555555555")
	st := fakeBackfillStore{memSink: newMemSink(), active: map[uuid.UUID]bool{deviceID: true, gatewayID: true}}
	body := batch(
		item(deviceID, 2, "2027-03-04T13:02:00Z", 1),
		item(foreign, 1, "2027-03-04T13:01:00Z", 1),
		`{}`,
		item(gatewayID, 1, "2027-03-04T13:01:00Z", 1),
		item(deviceID, 1, "2027-03-04T13:01:00Z", 1),
		item(deviceID, 2, "2027-03-04T13:02:00Z", 1),
	)
	store := func() BackfillResult {
		rs, idx, rej, err := ParseBackfill(orgID, body, received)
		if err != nil {
			t.Fatal(err)
		}
		res, err := StoreBackfill(context.Background(), st, orgID, len(rs)+len(rej), rs, idx, rej)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := store()
	b, _ := json.Marshal(first)
	want := `{"received":6,"inserted":3,"duplicates":1,"droppedRevoked":0,"rejected":[{"index":1,"code":"unknown_device","field":"deviceId"},{"index":2,"code":"missing_field","field":"deviceId"}]}`
	if string(b) != want {
		t.Fatalf("first\n got %s\nwant %s", b, want)
	}
	again := store()
	if again.Inserted != 0 || again.Duplicates != 4 || st.count() != 3 {
		t.Fatalf("resend: %+v, %d stored", again, st.count())
	}
}

func BenchmarkDecode(b *testing.B) {
	body := []byte(`{"seq":18234,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":8420,"doorOpen":true,"batteryPct":71}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Decode(orgID, deviceID, body, received, SourceMQTT); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseBackfill1000(b *testing.B) {
	items := make([]string, MaxBackfillReadings)
	for i := range items {
		items[i] = item(deviceID, int64(i), received.Add(-time.Duration(i)*time.Minute).Format(time.RFC3339), 4000+i)
	}
	body := batch(items...)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if rs, _, _, err := ParseBackfill(orgID, body, received); err != nil || len(rs) != MaxBackfillReadings {
			b.Fatal(err)
		}
	}
}
