package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
)

func (e *env) addAlert(t *testing.T, org string, opened time.Time) alerts.Alert {
	t.Helper()
	limit, observed := int64(30*60000), int64(42*60000)
	return e.alerts.Add(alerts.Alert{
		OrgID: e.orgID(org), ShipmentID: uuid.New(), ShipmentReference: "SHP-" + org, AssignmentID: uuid.New(),
		DeviceID: uuid.New(), DeviceSerial: "SN-1", RuleID: "R-EXC-DUR-1", Rule: "excursion_duration", Direction: "high",
		EpisodeKey: "high@" + opened.Format(time.RFC3339Nano), EpisodeStart: opened.Add(-42 * time.Minute), EpisodeEnd: opened,
		LimitMs: &limit, ObservedMs: &observed, EngineVersion: "rules-1.0.0", OpenedAt: opened,
	})
}

func TestAlertAcknowledgeAndResolve(t *testing.T) {
	e := newEnv(t, false)
	dana, quinn, ari := e.login(t, "dana@nordic.test"), e.login(t, "quinn@nordic.test"), e.login(t, "ari@nordic.test")
	a := e.addAlert(t, "nordic", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	path := "/api/v1/orgs/nordic/alerts/" + a.ID.String()

	rr := e.do(t, ari, http.MethodGet, path, nil)
	want(t, rr, http.StatusOK, "")
	got := decode[AlertDetailJSON](t, rr)
	if got.Status != "open" || got.Version != 1 || got.RuleText != "temperature above range for too long" ||
		strings.Join(actions(got.AllowedActions), ",") != "acknowledge,resolve" || len(got.Events) != 0 {
		t.Fatalf("%+v", got)
	}

	// Auditors read only; dispatchers acknowledge but cannot resolve.
	want(t, e.do(t, ari, http.MethodPost, path+"/acknowledge", map[string]any{"version": 1}), http.StatusForbidden, "forbidden")
	want(t, e.do(t, dana, http.MethodPost, path+"/resolve", map[string]any{"version": 1, "note": "ok"}), http.StatusForbidden, "forbidden")
	want(t, e.do(t, dana, http.MethodPost, path+"/acknowledge", map[string]any{"version": 0}), http.StatusUnprocessableEntity, "validation_failed")
	long := strings.Repeat("x", alerts.MaxAckNote+1)
	want(t, e.do(t, dana, http.MethodPost, path+"/acknowledge", map[string]any{"version": 1, "note": long}), http.StatusUnprocessableEntity, "validation_failed")

	rr = e.do(t, dana, http.MethodPost, path+"/acknowledge", map[string]any{"version": 1, "note": "  Driver checking the reefer  "})
	want(t, rr, http.StatusOK, "")
	got = decode[AlertDetailJSON](t, rr)
	if got.Status != "acknowledged" || got.Version != 2 || got.AckNote != "Driver checking the reefer" || got.AcknowledgedAt == nil ||
		len(got.Events) != 1 || got.Events[0].Type != "acknowledged" || strings.Join(actions(got.AllowedActions), ",") != "resolve" {
		t.Fatalf("%+v", got)
	}

	// A second tab still on version 1: 409 with the current alert.
	rr = e.do(t, quinn, http.MethodPost, path+"/acknowledge", map[string]any{"version": 1})
	want(t, rr, http.StatusConflict, "stale_version")
	if !strings.Contains(rr.Body.String(), `"current"`) || !strings.Contains(rr.Body.String(), `"acknowledged"`) {
		t.Fatalf("conflict without the current alert: %s", rr.Body)
	}
	want(t, e.do(t, quinn, http.MethodPost, path+"/acknowledge", map[string]any{"version": 2}), http.StatusConflict, "invalid_transition")

	rr = e.do(t, quinn, http.MethodPost, path+"/resolve", map[string]any{"version": 2, "note": "   "})
	want(t, rr, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(rr.Body.String(), `"note"`) {
		t.Fatalf("no note problem: %s", rr.Body)
	}
	want(t, e.do(t, quinn, http.MethodPost, path+"/resolve", map[string]any{"version": 2, "note": "bad\u0007bell"}), http.StatusUnprocessableEntity, "validation_failed")
	rr = e.do(t, quinn, http.MethodPost, path+"/resolve", map[string]any{"version": 2, "note": "Product released: stability data covers 42 min at 9 °C"})
	want(t, rr, http.StatusOK, "")
	got = decode[AlertDetailJSON](t, rr)
	if got.Status != "resolved" || got.Version != 3 || got.ResolvedBy == nil || len(got.Events) != 2 || len(got.AllowedActions) != 0 {
		t.Fatalf("%+v", got)
	}
	want(t, e.do(t, quinn, http.MethodPost, path+"/resolve", map[string]any{"version": 3, "note": "again"}), http.StatusConflict, "invalid_transition")
}

func TestAlertsAreOrgScoped(t *testing.T) {
	e := newEnv(t, false)
	dana, fran := e.login(t, "dana@nordic.test"), e.login(t, "fran@fresh.test")
	a := e.addAlert(t, "nordic", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))

	// Fran is a member of fresh only: nordic itself is not found, and the
	// nordic alert is not found under fresh either.
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/nordic/alerts/"+a.ID.String(), nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/alerts/"+a.ID.String(), nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, fran, http.MethodPost, "/api/v1/orgs/fresh/alerts/"+a.ID.String()+"/acknowledge", map[string]any{"version": 1}),
		http.StatusNotFound, "not_found")
	want(t, e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/alerts/not-a-uuid", nil), http.StatusNotFound, "not_found")
	rr := e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/alerts", nil)
	want(t, rr, http.StatusOK, "")
	if strings.Contains(rr.Body.String(), a.ID.String()) {
		t.Fatalf("other organization's alert listed: %s", rr.Body)
	}
	// Device admins have no alert permission.
	want(t, e.do(t, e.login(t, "devi@nordic.test"), http.MethodGet, "/api/v1/orgs/nordic/alerts", nil), http.StatusForbidden, "forbidden")
}

func TestAlertList(t *testing.T) {
	e := newEnv(t, false)
	dana := e.login(t, "dana@nordic.test")
	t0 := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	var ids []uuid.UUID
	for i := range 5 {
		ids = append(ids, e.addAlert(t, "nordic", t0.Add(time.Duration(i)*time.Minute)).ID)
	}
	ack := "/api/v1/orgs/nordic/alerts/" + ids[1].String() + "/acknowledge"
	want(t, e.do(t, dana, http.MethodPost, ack, map[string]any{"version": 1}), http.StatusOK, "")

	type page struct {
		Alerts     []AlertJSON `json:"alerts"`
		NextCursor *string     `json:"nextCursor"`
	}
	var seen []uuid.UUID
	url := "/api/v1/orgs/nordic/alerts?limit=2"
	for range 4 {
		rr := e.do(t, dana, http.MethodGet, url, nil)
		want(t, rr, http.StatusOK, "")
		p := decode[page](t, rr)
		for _, a := range p.Alerts {
			seen = append(seen, a.ID)
		}
		if p.NextCursor == nil {
			break
		}
		url = "/api/v1/orgs/nordic/alerts?limit=2&cursor=" + *p.NextCursor
	}
	if len(seen) != 5 || seen[0] != ids[4] || seen[4] != ids[0] {
		t.Fatalf("pages %v, want newest first %v", seen, ids)
	}

	rr := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/alerts?status=acknowledged", nil)
	want(t, rr, http.StatusOK, "")
	if p := decode[page](t, rr); len(p.Alerts) != 1 || p.Alerts[0].ID != ids[1] {
		t.Fatalf("%+v", p)
	}
	rr = e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/alerts?status=closed&limit=0&cursor=x&shipmentId=y", nil)
	want(t, rr, http.StatusUnprocessableEntity, "validation_failed")
	for _, f := range []string{"status", "limit", "cursor", "shipmentId"} {
		if !strings.Contains(rr.Body.String(), `"`+f+`"`) {
			t.Errorf("no %s problem: %s", f, rr.Body)
		}
	}
}

func actions(as []alerts.Action) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = string(a)
	}
	return out
}
