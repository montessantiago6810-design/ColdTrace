package api

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

func openCase(t *testing.T, e *env, c *client) CaseDetailJSON {
	t.Helper()
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-7", 12)
	rr := e.do(t, c, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "Door event"})
	want(t, rr, http.StatusCreated, "")
	return decode[CaseDetailJSON](t, rr)
}

func TestDispositionNeedsStepUpAndIsFinal(t *testing.T) {
	e := newEnv(t, false)
	quinn, sam, ari := e.login(t, "quinn@nordic.test"), e.login(t, "sam@nordic.test"), e.login(t, "ari@nordic.test")
	c := openCase(t, e, quinn)
	path := "/api/v1/orgs/nordic/cases/" + c.ID.String() + "/disposition"
	body := map[string]any{"decision": "release", "rationale": "No excursion; door event under a minute.", "snapshotSha256": c.SnapshotSHA256, "password": pw}

	want(t, e.do(t, ari, http.MethodGet, path, nil), http.StatusNotFound, "no_disposition")
	// Only quality reviewers decide; site managers and auditors cannot.
	want(t, e.do(t, sam, http.MethodPost, path, body), http.StatusForbidden, "forbidden")
	want(t, e.do(t, ari, http.MethodPost, path, body), http.StatusForbidden, "forbidden")
	want(t, e.do(t, &client{cookie: quinn.cookie}, http.MethodPost, path, body), http.StatusForbidden, "csrf_failed")

	// The session alone is not enough: no password, or a wrong one.
	noPw := map[string]any{"decision": "release", "rationale": "x", "snapshotSha256": c.SnapshotSHA256}
	want(t, e.do(t, quinn, http.MethodPost, path, noPw), http.StatusUnprocessableEntity, "validation_failed")
	wrong := map[string]any{"decision": "release", "rationale": "x", "snapshotSha256": c.SnapshotSHA256, "password": "not my password!"}
	rr := e.do(t, quinn, http.MethodPost, path, wrong)
	want(t, rr, http.StatusForbidden, "reauthentication_failed")
	if strings.Contains(rr.Body.String(), "not my password") {
		t.Fatal("the password was echoed")
	}
	// Deciding on another snapshot is refused before the password is used.
	other := map[string]any{"decision": "release", "rationale": "x", "snapshotSha256": strings.Repeat("a", 64), "password": "anything at all"}
	want(t, e.do(t, quinn, http.MethodPost, path, other), http.StatusConflict, "snapshot_mismatch")
	bad := map[string]any{"decision": "destroy", "rationale": "", "snapshotSha256": c.SnapshotSHA256, "password": pw}
	rr = e.do(t, quinn, http.MethodPost, path, bad)
	want(t, rr, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(rr.Body.String(), `"decision"`) || !strings.Contains(rr.Body.String(), `"rationale"`) {
		t.Fatalf("fields: %s", rr.Body)
	}

	rr = e.do(t, quinn, http.MethodPost, path, body)
	want(t, rr, http.StatusCreated, "")
	got := decode[DispositionJSON](t, rr)
	if got.Decision != cases.DecisionRelease || got.SnapshotSHA256 != c.SnapshotSHA256 || got.DecidedBy == (uuid.UUID{}) ||
		!got.RecordIntact || len(got.RecordSHA256) != 64 || got.DecidedAt.Before(got.ReauthenticatedAt) {
		t.Fatalf("%+v", got)
	}
	want(t, e.do(t, quinn, http.MethodPost, path, map[string]any{"decision": "reject", "rationale": "again", "snapshotSha256": c.SnapshotSHA256, "password": pw}),
		http.StatusConflict, "disposition_exists")
	rr = e.do(t, ari, http.MethodGet, path, nil)
	want(t, rr, http.StatusOK, "")
	if decode[DispositionJSON](t, rr).ID != got.ID {
		t.Fatal("auditor reads another record")
	}

	// Other organizations see nothing.
	fran := e.login(t, "fran@fresh.test")
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/cases/"+c.ID.String()+"/disposition", nil), http.StatusNotFound, "not_found")
}

func TestDispositionStepUpIsRateLimited(t *testing.T) {
	e := newEnv(t, false)
	quinn := e.login(t, "quinn@nordic.test")
	c := openCase(t, e, quinn)
	path := "/api/v1/orgs/nordic/cases/" + c.ID.String() + "/disposition"
	wrong := map[string]any{"decision": "reject", "rationale": "x", "snapshotSha256": c.SnapshotSHA256, "password": "guess guess guess"}
	for range 3 {
		want(t, e.do(t, quinn, http.MethodPost, path, wrong), http.StatusForbidden, "reauthentication_failed")
	}
	right := map[string]any{"decision": "reject", "rationale": "x", "snapshotSha256": c.SnapshotSHA256, "password": pw}
	rr := e.do(t, quinn, http.MethodPost, path, right)
	want(t, rr, http.StatusTooManyRequests, "too_many_attempts")
	if rr.Header().Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	// Sign-in for the same person is a separate counter.
	e.login(t, "quinn@nordic.test")
}

func TestDispositionOnTamperedSnapshot(t *testing.T) {
	e := newEnv(t, false)
	quinn := e.login(t, "quinn@nordic.test")
	c := openCase(t, e, quinn)
	e.cases.Tamper(c.ID, func(b []byte) []byte { return bytes.Replace(b, []byte("SHP-7"), []byte("SHP-8"), 1) })
	path := "/api/v1/orgs/nordic/cases/" + c.ID.String()
	want(t, e.do(t, quinn, http.MethodPost, path+"/disposition",
		map[string]any{"decision": "release", "rationale": "x", "snapshotSha256": c.SnapshotSHA256, "password": pw}), http.StatusConflict, "snapshot_not_verified")
	want(t, e.do(t, quinn, http.MethodGet, path+"/report.csv", nil), http.StatusConflict, "snapshot_not_verified")
}

func TestCaseReportCSV(t *testing.T) {
	e := newEnv(t, false)
	quinn, ari, dana := e.login(t, "quinn@nordic.test"), e.login(t, "ari@nordic.test"), e.login(t, "dana@nordic.test")
	c := openCase(t, e, quinn)
	path := "/api/v1/orgs/nordic/cases/" + c.ID.String() + "/report.csv"
	want(t, e.do(t, dana, http.MethodGet, path, nil), http.StatusForbidden, "forbidden")

	rr := e.do(t, ari, http.MethodGet, path, nil)
	want(t, rr, http.StatusOK, "")
	h := rr.Header()
	if h.Get("Content-Type") != "text/csv; charset=utf-8" || h.Get("X-Snapshot-SHA256") != c.SnapshotSHA256 ||
		!strings.Contains(h.Get("Content-Disposition"), "CASE-000001-report.csv") || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", h)
	}
	if !strings.Contains(rr.Body.String(), "disposition,decision,pending\n") {
		t.Fatalf("no pending row:\n%s", rr.Body)
	}

	want(t, e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases/"+c.ID.String()+"/disposition",
		map[string]any{"decision": "quarantine", "rationale": "Hold.", "snapshotSha256": c.SnapshotSHA256, "password": pw}), http.StatusCreated, "")
	rr = e.do(t, ari, http.MethodGet, path, nil)
	want(t, rr, http.StatusOK, "")
	blocks := strings.Split(strings.TrimSuffix(rr.Body.String(), "\n"), "\n\n")
	if len(blocks) != 4 || !strings.Contains(blocks[0], "disposition,decision,quarantine\n") {
		t.Fatalf("report:\n%s", rr.Body)
	}
	readings, err := csv.NewReader(strings.NewReader(blocks[3])).ReadAll()
	if err != nil || len(readings) != 13 {
		t.Fatalf("readings %d rows, %v", len(readings), err)
	}
}
