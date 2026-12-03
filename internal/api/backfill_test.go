package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
)

var (
	bfNow     = time.Date(2027, 3, 4, 14, 0, 0, 0, time.UTC)
	nordicOrg = uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000001")
	freshOrg  = uuid.MustParse("aaaaaaaa-0000-4000-8000-000000000002")
)

type bfDevice struct {
	org     uuid.UUID
	secret  string
	gateway bool
	active  bool
}

// bfStore is an in-memory ingest.BackfillStore keyed like the database.
type bfStore struct {
	mu      sync.Mutex
	devices map[uuid.UUID]*bfDevice
	rows    map[string]ingest.Reading
	failing bool
	// entered/release let a test hold a write in progress.
	entered chan struct{}
	release chan struct{}
	// revokeOnWrite revokes this device after the ownership check.
	revokeOnWrite uuid.UUID
}

func newBFStore() *bfStore {
	return &bfStore{devices: map[uuid.UUID]*bfDevice{}, rows: map[string]ingest.Reading{}}
}

func (s *bfStore) add(org uuid.UUID, gateway bool) (uuid.UUID, string) {
	id, secret := uuid.New(), "secret-"+uuid.NewString()
	s.devices[id] = &bfDevice{org: org, secret: secret, gateway: gateway, active: true}
	return id, secret
}

func (s *bfStore) Gateway(_ context.Context, id uuid.UUID) (ingest.Gateway, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing {
		return ingest.Gateway{}, false, errors.New("database down")
	}
	d, ok := s.devices[id]
	if !ok {
		return ingest.Gateway{}, false, nil
	}
	return ingest.Gateway{ID: id, OrgID: d.org, Key: ingest.SigningKey(d.secret), Active: d.active, IsGateway: d.gateway}, true, nil
}

func (s *bfStore) ActiveDevices(_ context.Context, org uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		if d, ok := s.devices[id]; ok && d.org == org && d.active {
			out[id] = true
		}
	}
	return out, nil
}

func (s *bfStore) WriteBatch(_ context.Context, rs []ingest.Reading) (ingest.WriteResult, error) {
	if s.entered != nil {
		s.entered <- struct{}{}
		<-s.release
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing {
		return ingest.WriteResult{}, errors.New("database down")
	}
	if d, ok := s.devices[s.revokeOnWrite]; ok {
		d.active = false
	}
	var res ingest.WriteResult
	for _, r := range rs {
		if d, ok := s.devices[r.DeviceID]; !ok || d.org != r.OrgID || !d.active {
			res.UnknownDevice++
			continue
		}
		k := fmt.Sprint(r.DeviceID, r.Seq, r.MeasuredAt.UnixMicro())
		if _, dup := s.rows[k]; dup {
			res.Duplicates++
			continue
		}
		s.rows[k] = r
		res.Inserted++
	}
	return res, nil
}

func (s *bfStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

type bfEnv struct {
	h     http.Handler
	store *bfStore
	now   time.Time
}

func newBFEnv(concurrency int) *bfEnv {
	e := &bfEnv{store: newBFStore(), now: bfNow}
	e.h = NewHandler(Options{Backfill: e.store, BackfillConcurrency: concurrency, Now: func() time.Time { return e.now }})
	return e
}

type bfReq struct {
	device    uuid.UUID
	secret    string
	ts        time.Time
	body      []byte
	ctype     string
	tamperSig func(string) string
}

func (e *bfEnv) post(r bfReq) *httptest.ResponseRecorder {
	if r.ts.IsZero() {
		r.ts = e.now
	}
	sig := ingest.Sign(ingest.SigningKey(r.secret), r.device, r.ts.Unix(), r.body)
	if r.tamperSig != nil {
		sig = r.tamperSig(sig)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/backfill", bytes.NewReader(r.body))
	if r.ctype == "" {
		r.ctype = "application/json"
	}
	req.Header.Set("Content-Type", r.ctype)
	req.Header.Set(ingest.HeaderDevice, r.device.String())
	req.Header.Set(ingest.HeaderTimestamp, fmt.Sprint(r.ts.Unix()))
	req.Header.Set(ingest.HeaderSignature, sig)
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	return rr
}

func bfItem(dev uuid.UUID, seq int64, at time.Time, temp int) map[string]any {
	return map[string]any{"deviceId": dev.String(), "seq": seq, "measuredAt": at.Format(time.RFC3339Nano), "tempCMilli": temp}
}

func bfBody(t *testing.T, items ...any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"readings": items})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func bfResult(t *testing.T, rr *httptest.ResponseRecorder) ingest.BackfillResult {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var res ingest.BackfillResult
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func wantError(t *testing.T, rr *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body struct{ Code string }
	_ = json.Unmarshal(rr.Body.Bytes(), &body)
	if rr.Code != status || body.Code != code {
		t.Fatalf("got %d %s, want %d %s", rr.Code, rr.Body, status, code)
	}
}

// TestBackfillAfterOutage replays a gateway that was offline for 25
// minutes: its sensor's readings arrive newest first, with duplicates and
// a skewed clock, then the whole batch is resent after a lost response.
func TestBackfillAfterOutage(t *testing.T) {
	e := newBFEnv(0)
	gw, secret := e.store.add(nordicOrg, true)
	sensor, _ := e.store.add(nordicOrg, false)

	start := bfNow.Add(-30 * time.Minute)
	var items []any
	for seq := int64(25); seq >= 1; seq-- { // newest first
		items = append(items, bfItem(sensor, seq, start.Add(time.Duration(seq)*time.Minute), 4000+int(seq)))
	}
	items = append(items,
		bfItem(sensor, 7, start.Add(7*time.Minute), 4007),                                   // duplicate in the batch
		bfItem(gw, 1, bfNow.Add(23*time.Hour), 2100),                                        // gateway clock ahead, still stored
		bfItem(sensor, 26, start.Add(26*time.Minute).In(time.FixedZone("CET", 3600)), 4026), // other offset
	)
	body := bfBody(t, items...)

	first := bfResult(t, e.post(bfReq{device: gw, secret: secret, body: body}))
	if first.Received != 28 || first.Inserted != 27 || first.Duplicates != 1 || len(first.Rejected) != 0 {
		t.Fatalf("first %+v", first)
	}
	// The response was lost; the gateway resends the same batch a minute later.
	e.now = e.now.Add(time.Minute)
	again := bfResult(t, e.post(bfReq{device: gw, secret: secret, body: body}))
	if again.Inserted != 0 || again.Duplicates != 28 || e.store.count() != 27 {
		t.Fatalf("resend %+v, %d stored", again, e.store.count())
	}
	for _, r := range e.store.rows {
		if r.Source != ingest.SourceBackfill || r.OrgID != nordicOrg || r.MeasuredAt.Location() != time.UTC {
			t.Fatalf("stored %+v", r)
		}
	}
}

func TestBackfillRejectsReadingsOneByOne(t *testing.T) {
	e := newBFEnv(0)
	gw, secret := e.store.add(nordicOrg, true)
	sensor, _ := e.store.add(nordicOrg, false)
	foreign, _ := e.store.add(freshOrg, false)
	revoked, _ := e.store.add(nordicOrg, false)
	e.store.devices[revoked].active = false

	body := bfBody(t,
		bfItem(sensor, 1, bfNow.Add(-time.Hour), 4100),
		bfItem(foreign, 1, bfNow.Add(-time.Hour), 4100),      // other organization
		bfItem(revoked, 1, bfNow.Add(-time.Hour), 4100),      // revoked device
		bfItem(uuid.New(), 1, bfNow.Add(-time.Hour), 4100),   // never registered
		bfItem(sensor, 2, bfNow.Add(-91*24*time.Hour), 4100), // too old even for backfill
		bfItem(sensor, 3, bfNow.Add(25*time.Hour), 4100),     // clock too far ahead
		map[string]any{"deviceId": sensor.String(), "seq": 4, "measuredAt": "yesterday", "tempCMilli": 1},
		map[string]any{"deviceId": sensor.String(), "seq": 5, "measuredAt": bfNow.Format(time.RFC3339), "tempCMilli": 250000},
		map[string]any{"deviceId": sensor.String(), "seq": -1, "measuredAt": bfNow.Format(time.RFC3339), "tempCMilli": 1},
		map[string]any{"deviceId": sensor.String(), "seq": 6, "measuredAt": bfNow.Format(time.RFC3339), "tempCMilli": 1, "orgId": freshOrg.String()},
		[]int{1, 2},
		bfItem(sensor, 7, bfNow.Add(-89*24*time.Hour), 4100), // old but within 90 days
	)
	res := bfResult(t, e.post(bfReq{device: gw, secret: secret, body: body}))
	got := make([]string, len(res.Rejected))
	for i, r := range res.Rejected {
		got[i] = fmt.Sprintf("%d:%s:%s", r.Index, r.Code, r.Field)
	}
	want := "1:unknown_device:deviceId 2:unknown_device:deviceId 3:unknown_device:deviceId 4:out_of_range:measuredAt " +
		"5:out_of_range:measuredAt 6:invalid_time:measuredAt 7:out_of_range:tempCMilli 8:out_of_range:seq 9:malformed_json:orgId 10:malformed_json:"
	if strings.Join(got, " ") != want || res.Inserted != 2 || res.Received != 12 {
		t.Fatalf("got %+v\nrejected %s\nwant     %s", res, strings.Join(got, " "), want)
	}
}

func TestBackfillAuthentication(t *testing.T) {
	e := newBFEnv(0)
	gw, secret := e.store.add(nordicOrg, true)
	sensor, sensorSecret := e.store.add(nordicOrg, false)
	gone, goneSecret := e.store.add(nordicOrg, true)
	e.store.devices[gone].active = false
	otherGW, _ := e.store.add(freshOrg, true)
	body := bfBody(t, bfItem(sensor, 1, bfNow.Add(-time.Minute), 4100))

	cases := map[string]bfReq{
		"wrong secret":            {device: gw, secret: "guess", body: body},
		"sensor key":              {device: sensor, secret: sensorSecret, body: body},
		"revoked gateway":         {device: gone, secret: goneSecret, body: body},
		"unknown device":          {device: uuid.New(), secret: secret, body: body},
		"another gateway's id":    {device: otherGW, secret: secret, body: body},
		"replayed after 6 min":    {device: gw, secret: secret, body: body, ts: bfNow.Add(-6 * time.Minute)},
		"signed in the future":    {device: gw, secret: secret, body: body, ts: bfNow.Add(6 * time.Minute)},
		"missing signature":       {device: gw, secret: secret, body: body, tamperSig: func(string) string { return "" }},
		"signature of other body": {device: gw, secret: secret, body: body, tamperSig: func(string) string { return ingest.Sign(ingest.SigningKey(secret), gw, bfNow.Unix(), []byte("{}")) }},
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			wantError(t, e.post(r), http.StatusUnauthorized, "invalid_signature")
		})
	}
	if e.store.count() != 0 {
		t.Fatalf("%d readings stored by refused requests", e.store.count())
	}
	// Signed four minutes ago: inside the window.
	bfResult(t, e.post(bfReq{device: gw, secret: secret, body: body, ts: bfNow.Add(-4 * time.Minute)}))
}

func TestBackfillRequestShape(t *testing.T) {
	e := newBFEnv(0)
	gw, secret := e.store.add(nordicOrg, true)
	big := bytes.Repeat([]byte(" "), ingest.MaxBackfillBody+1)

	wantError(t, e.post(bfReq{device: gw, secret: secret, body: []byte(`{"readings":[]}`), ctype: "text/plain"}), http.StatusUnsupportedMediaType, "unsupported_media_type")
	wantError(t, e.post(bfReq{device: gw, secret: secret, body: big}), http.StatusRequestEntityTooLarge, "body_too_large")
	wantError(t, e.post(bfReq{device: gw, secret: secret, body: []byte(`{"readings":[]}`)}), http.StatusBadRequest, "invalid_batch")
	wantError(t, e.post(bfReq{device: gw, secret: secret, body: []byte(`not json`)}), http.StatusBadRequest, "invalid_batch")
	// Shape errors are only reported to an authenticated gateway.
	wantError(t, e.post(bfReq{device: gw, secret: "guess", body: []byte(`not json`)}), http.StatusUnauthorized, "invalid_signature")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/ingest/backfill", nil)
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", rr.Code)
	}
}

func TestBackfillStorageFailureAsksForResend(t *testing.T) {
	e := newBFEnv(0)
	gw, secret := e.store.add(nordicOrg, true)
	body := bfBody(t, bfItem(gw, 1, bfNow.Add(-time.Minute), 4100))
	e.store.failing = true
	rr := e.post(bfReq{device: gw, secret: secret, body: body})
	wantError(t, rr, http.StatusServiceUnavailable, "storage_unavailable")
	if rr.Header().Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	e.store.failing = false
	if res := bfResult(t, e.post(bfReq{device: gw, secret: secret, body: body})); res.Inserted != 1 {
		t.Fatalf("resend %+v", res)
	}
}

func TestBackfillDeviceRevokedDuringWrite(t *testing.T) {
	e := newBFEnv(0)
	gw, secret := e.store.add(nordicOrg, true)
	sensor, _ := e.store.add(nordicOrg, false)
	e.store.revokeOnWrite = sensor
	body := bfBody(t, bfItem(sensor, 1, bfNow.Add(-time.Minute), 4100), bfItem(gw, 1, bfNow.Add(-time.Minute), 2000))
	res := bfResult(t, e.post(bfReq{device: gw, secret: secret, body: body}))
	if res.Inserted != 1 || res.DroppedRevoked != 1 {
		t.Fatalf("%+v", res)
	}
}

// TestBackfillBackpressure holds one batch in the database and checks that
// a second gateway is told to retry instead of queueing without bound.
func TestBackfillBackpressure(t *testing.T) {
	e := newBFEnv(1)
	e.store.entered, e.store.release = make(chan struct{}), make(chan struct{})
	gw1, s1 := e.store.add(nordicOrg, true)
	gw2, s2 := e.store.add(freshOrg, true)

	held := bfBody(t, bfItem(gw1, 1, bfNow, 1))
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- e.post(bfReq{device: gw1, secret: s1, body: held}) }()
	<-e.store.entered

	rr := e.post(bfReq{device: gw2, secret: s2, body: bfBody(t, bfItem(gw2, 1, bfNow, 1))})
	wantError(t, rr, http.StatusServiceUnavailable, "busy")
	if rr.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After %q", rr.Header().Get("Retry-After"))
	}
	close(e.store.release)
	if res := bfResult(t, <-done); res.Inserted != 1 {
		t.Fatalf("held batch %+v", res)
	}
	// The slot is free again.
	e.store.entered = nil
	if res := bfResult(t, e.post(bfReq{device: gw2, secret: s2, body: bfBody(t, bfItem(gw2, 1, bfNow, 1))})); res.Inserted != 1 {
		t.Fatalf("retry %+v", res)
	}
}
