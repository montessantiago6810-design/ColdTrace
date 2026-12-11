package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

func TestCaseCreateFreezesVerifiedSnapshot(t *testing.T) {
	e := newEnv(t, false)
	quinn, sam, ari, dana := e.login(t, "quinn@nordic.test"), e.login(t, "sam@nordic.test"), e.login(t, "ari@nordic.test"), e.login(t, "dana@nordic.test")
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-1", 30)
	alert := e.cases.AddAlert(ship)

	body := map[string]any{"shipmentId": ship, "alertId": alert, "title": "  Reefer excursion on leg 2 ", "note": "Driver reported\na door left open"}
	// Dispatchers and auditors cannot open cases.
	want(t, e.do(t, dana, http.MethodPost, "/api/v1/orgs/nordic/cases", body), http.StatusForbidden, "forbidden")
	want(t, e.do(t, ari, http.MethodPost, "/api/v1/orgs/nordic/cases", body), http.StatusForbidden, "forbidden")
	// Writes need the CSRF token.
	want(t, e.do(t, &client{cookie: quinn.cookie}, http.MethodPost, "/api/v1/orgs/nordic/cases", body), http.StatusForbidden, "csrf_failed")

	rr := e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", body)
	want(t, rr, http.StatusCreated, "")
	got := decode[CaseDetailJSON](t, rr)
	if got.Reference != "CASE-000001" || got.Title != "Reefer excursion on leg 2" || !got.Verified || got.Readings != 30 ||
		got.AlertID == nil || *got.AlertID != alert || len(got.SnapshotSHA256) != 64 {
		t.Fatalf("%+v", got.CaseJSON)
	}
	var snap cases.Snapshot
	if err := json.Unmarshal(got.Snapshot, &snap); err != nil || snap.CaseID != got.ID || snap.Reference != got.Reference ||
		snap.Shipment.ID != ship || snap.ReadingCount() != 30 {
		t.Fatalf("snapshot %+v, %v", snap, err)
	}
	if cases.Digest(got.Snapshot) != got.SnapshotSHA256 {
		t.Fatal("snapshot in the response is not the hashed bytes")
	}

	// One case per alert.
	rr = e.do(t, sam, http.MethodPost, "/api/v1/orgs/nordic/cases", body)
	want(t, rr, http.StatusConflict, "case_exists")
	if !strings.Contains(rr.Body.String(), got.ID.String()) {
		t.Fatalf("conflict without the existing case: %s", rr.Body)
	}
	// Without an alert any number of cases; numbers keep counting.
	rr = e.do(t, sam, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "Late delivery review"})
	want(t, rr, http.StatusCreated, "")
	second := decode[CaseDetailJSON](t, rr)
	if second.Reference != "CASE-000002" {
		t.Fatalf("second reference %s", second.Reference)
	}

	// Auditors read cases; the list is newest first and filters by shipment.
	rr = e.do(t, ari, http.MethodGet, "/api/v1/orgs/nordic/cases?shipmentId="+ship.String(), nil)
	want(t, rr, http.StatusOK, "")
	list := decode[struct{ Cases []CaseJSON }](t, rr)
	if len(list.Cases) != 2 || list.Cases[0].ID != second.ID {
		t.Fatalf("list %+v", list)
	}
	want(t, e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/cases", nil), http.StatusForbidden, "forbidden")

	// The raw snapshot is the hashed bytes, with the hash in a header.
	rr = e.do(t, ari, http.MethodGet, "/api/v1/orgs/nordic/cases/"+got.ID.String()+"/snapshot", nil)
	want(t, rr, http.StatusOK, "")
	if cases.Digest(rr.Body.Bytes()) != got.SnapshotSHA256 || rr.Header().Get("X-Snapshot-SHA256") != got.SnapshotSHA256 ||
		rr.Header().Get("X-Snapshot-Verified") != "true" || !strings.Contains(rr.Header().Get("Content-Disposition"), "CASE-000001") {
		t.Fatalf("raw snapshot headers %v", rr.Header())
	}
}

func TestCaseInputAndScope(t *testing.T) {
	e := newEnv(t, false)
	quinn, fran := e.login(t, "quinn@nordic.test"), e.login(t, "fran@fresh.test")
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-1", 3)
	otherShip := e.cases.AddShipment(e.orgID("nordic"), "SHP-2", 3)
	otherAlert := e.cases.AddAlert(otherShip)
	freshShip := e.cases.AddShipment(e.orgID("fresh"), "SHP-F", 3)

	cases422 := []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{"shipmentId": ship, "title": "   "}, "title"},
		{map[string]any{"shipmentId": ship, "title": strings.Repeat("t", cases.MaxTitle+1)}, "title"},
		{map[string]any{"shipmentId": ship, "title": "two\nlines"}, "title"},
		{map[string]any{"shipmentId": ship, "title": "ok", "note": strings.Repeat("n", cases.MaxNote+1)}, "note"},
		{map[string]any{"shipmentId": ship, "title": "ok", "note": "bell\u0007"}, "note"},
		{map[string]any{"shipmentId": "nope", "title": "ok"}, "shipmentId"},
		{map[string]any{"shipmentId": ship, "alertId": "nope", "title": "ok"}, "alertId"},
		// Another organization's shipment looks like an unknown one.
		{map[string]any{"shipmentId": freshShip, "title": "ok"}, "shipmentId"},
		// An alert of another shipment of the same organization.
		{map[string]any{"shipmentId": ship, "alertId": otherAlert, "title": "ok"}, "alertId"},
	}
	for _, c := range cases422 {
		rr := e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", c.body)
		want(t, rr, http.StatusUnprocessableEntity, "validation_failed")
		if !strings.Contains(rr.Body.String(), `"`+c.field+`"`) {
			t.Errorf("%v: no %s problem in %s", c.body, c.field, rr.Body)
		}
	}
	want(t, e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "ok", "extra": 1}),
		http.StatusBadRequest, "malformed_json")

	e.cases.MaxReadings = 2
	want(t, e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "ok"}),
		http.StatusUnprocessableEntity, "snapshot_too_large")
	e.cases.MaxReadings = cases.MaxSnapshotReadings

	rr := e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "ok"})
	want(t, rr, http.StatusCreated, "")
	id := decode[CaseDetailJSON](t, rr).ID

	// Fran (fresh) cannot see Nordic's case, in either org path.
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/nordic/cases/"+id.String(), nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/cases/"+id.String(), nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/cases/"+id.String()+"/snapshot", nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/not-a-uuid", nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+uuid.NewString(), nil), http.StatusNotFound, "not_found")
}

func TestTamperedSnapshotIsFlagged(t *testing.T) {
	e := newEnv(t, false)
	quinn := e.login(t, "quinn@nordic.test")
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-1", 5)
	rr := e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "ok"})
	want(t, rr, http.StatusCreated, "")
	created := decode[CaseDetailJSON](t, rr)

	// A reading edited from 5.000 °C to 4.000 °C after the case was opened.
	e.cases.Tamper(created.ID, func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"tempCMilli":5000`), []byte(`"tempCMilli":4000`), 1)
	})
	rr = e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+created.ID.String(), nil)
	want(t, rr, http.StatusOK, "")
	got := decode[CaseDetailJSON](t, rr)
	if got.Verified || string(got.Snapshot) != "null" || got.SnapshotSHA256 != created.SnapshotSHA256 {
		t.Fatalf("tampered snapshot served as verified: %+v", got.CaseJSON)
	}
	rr = e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+created.ID.String()+"/snapshot", nil)
	if rr.Header().Get("X-Snapshot-Verified") != "false" || cases.Digest(rr.Body.Bytes()) == created.SnapshotSHA256 {
		t.Fatalf("raw tampered snapshot: %v", rr.Header())
	}
}
