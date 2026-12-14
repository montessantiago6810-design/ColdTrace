package api

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/board"
)

// fakeBoard returns fixed rows per organization and records the clock it
// was asked with.
type fakeBoard struct {
	mu   sync.Mutex
	rows map[uuid.UUID][]board.Row
}

func (f *fakeBoard) set(org uuid.UUID, rows ...board.Row) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rows == nil {
		f.rows = map[uuid.UUID][]board.Row{}
	}
	f.rows[org] = rows
}

func (f *fakeBoard) Rows(_ context.Context, org uuid.UUID, _ time.Time) ([]board.Row, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[org], false, nil
}

func TestBoardRanksAndScopes(t *testing.T) {
	e := newEnv(t, false)
	dana, ari, devi, fran := e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test"), e.login(t, "devi@nordic.test"), e.login(t, "fran@fresh.test")
	recent := time.Now().UTC().Add(-time.Minute)
	stale := time.Now().UTC().Add(-time.Hour)
	e.board.set(e.orgID("nordic"),
		board.Row{ShipmentID: uuid.New(), Reference: "SHP-OK", Status: "in_transit", ActiveSensors: 1, LastReadingAt: &recent},
		board.Row{ShipmentID: uuid.New(), Reference: "SHP-ALERT", Status: "in_transit", ActiveSensors: 1, LastReadingAt: &recent,
			OpenAlerts: 1, OldestOpenAlertAt: &recent},
		board.Row{ShipmentID: uuid.New(), Reference: "SHP-STALE", Status: "in_transit", ActiveSensors: 1, LastReadingAt: &stale},
	)
	e.board.set(e.orgID("fresh"), board.Row{ShipmentID: uuid.New(), Reference: "SHP-FRESH", Status: "planned"})

	for _, c := range []*client{dana, ari} {
		rr := e.do(t, c, http.MethodGet, "/api/v1/orgs/nordic/board", nil)
		want(t, rr, http.StatusOK, "")
		got := decode[BoardJSON](t, rr)
		refs := []string{}
		for _, en := range got.Entries {
			refs = append(refs, en.Reference)
		}
		if len(refs) != 3 || refs[0] != "SHP-ALERT" || refs[1] != "SHP-STALE" || refs[2] != "SHP-OK" {
			t.Fatalf("order %v", refs)
		}
		if got.Entries[1].Freshness != "stale" || got.Entries[1].DataAgeSeconds == nil || *got.Entries[1].DataAgeSeconds < 3500 ||
			got.Entries[0].Reasons[0] != board.ReasonOpenAlert || got.Policy.StaleAfterSeconds != 900 {
			t.Fatalf("%+v", got)
		}
	}
	want(t, e.do(t, devi, http.MethodGet, "/api/v1/orgs/nordic/board", nil), http.StatusForbidden, "forbidden")
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/nordic/board", nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, nil, http.MethodGet, "/api/v1/orgs/nordic/board", nil), http.StatusUnauthorized, "unauthenticated")

	rr := e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/board", nil)
	if got := decode[BoardJSON](t, rr); len(got.Entries) != 1 || got.Entries[0].Reference != "SHP-FRESH" {
		t.Fatalf("fresh board %+v", got)
	}
}
