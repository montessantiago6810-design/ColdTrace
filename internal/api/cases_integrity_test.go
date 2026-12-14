package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

// rawSnapshot returns the "snapshot" member of a case detail body exactly
// as it appears in the response.
func rawSnapshot(t *testing.T, body []byte) []byte {
	t.Helper()
	var d struct {
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return d.Snapshot
}

// The snapshot in POST and GET answers must be byte for byte what was
// hashed, so a client can verify it without downloading it again. Text
// with <, > and & is where a JSON encoder's HTML escaping would differ.
func TestCaseDetailCarriesTheHashedBytes(t *testing.T) {
	e := newEnv(t, false)
	quinn, ari := e.login(t, "quinn@nordic.test"), e.login(t, "ari@nordic.test")
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-<A&B>", 4)
	title := `Pallet <A> & "B" → 2–8 °C`

	rr := e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": title})
	want(t, rr, http.StatusCreated, "")
	created := decode[CaseDetailJSON](t, rr)
	if created.Title != title {
		t.Fatalf("title %q", created.Title)
	}
	if got := rawSnapshot(t, rr.Body.Bytes()); cases.Digest(got) != created.SnapshotSHA256 || len(got) != created.SnapshotBytes {
		t.Fatalf("POST snapshot is not the hashed bytes:\n%s", got)
	}

	rr = e.do(t, ari, http.MethodGet, "/api/v1/orgs/nordic/cases/"+created.ID.String(), nil)
	want(t, rr, http.StatusOK, "")
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(rr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("detail headers %v", rr.Header())
	}
	got := rawSnapshot(t, rr.Body.Bytes())
	if cases.Digest(got) != created.SnapshotSHA256 {
		t.Fatalf("GET snapshot is not the hashed bytes:\n%s", got)
	}
	if _, err := cases.Verify(got, created.SnapshotSHA256); err != nil {
		t.Fatalf("client-side verify: %v", err)
	}

	raw := e.do(t, ari, http.MethodGet, "/api/v1/orgs/nordic/cases/"+created.ID.String()+"/snapshot", nil)
	if raw.Body.String() != string(got) || raw.Header().Get("Content-Length") != strconv.Itoa(created.SnapshotBytes) ||
		raw.Header().Get("X-Snapshot-Format") != cases.SnapshotFormat {
		t.Fatalf("download differs from the detail snapshot: %v", raw.Header())
	}
	// Lists never carry snapshot bytes.
	rr = e.do(t, ari, http.MethodGet, "/api/v1/orgs/nordic/cases", nil)
	if strings.Contains(rr.Body.String(), `"snapshot"`) || strings.Contains(rr.Body.String(), "tempCMilli") {
		t.Fatalf("list carries the snapshot: %s", rr.Body)
	}
}

// A snapshot whose hash was recomputed after an edit is still caught: the
// bytes are no longer what the encoder writes for their content.
func TestRehashedSnapshotIsFlagged(t *testing.T) {
	e := newEnv(t, false)
	quinn := e.login(t, "quinn@nordic.test")
	ship := e.cases.AddShipment(e.orgID("nordic"), "SHP-1", 3)
	rr := e.do(t, quinn, http.MethodPost, "/api/v1/orgs/nordic/cases", map[string]any{"shipmentId": ship, "title": "ok"})
	want(t, rr, http.StatusCreated, "")
	created := decode[CaseDetailJSON](t, rr)

	var rehashed string
	e.cases.TamperWithHash(created.ID, func(b []byte) []byte {
		// Same readings, but written with a space after every colon.
		return []byte(strings.ReplaceAll(string(b), `":`, `": `))
	}, func(digest string) { rehashed = digest })
	rr = e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+created.ID.String(), nil)
	want(t, rr, http.StatusOK, "")
	got := decode[CaseDetailJSON](t, rr)
	if got.Verified || string(got.Snapshot) != "null" || got.SnapshotSHA256 != rehashed {
		t.Fatalf("re-hashed snapshot served as verified: %+v", got.CaseJSON)
	}
	raw := e.do(t, quinn, http.MethodGet, "/api/v1/orgs/nordic/cases/"+created.ID.String()+"/snapshot", nil)
	if raw.Header().Get("X-Snapshot-Verified") != "false" || cases.Digest(raw.Body.Bytes()) != rehashed {
		t.Fatalf("raw re-hashed snapshot: %v", raw.Header())
	}
}
