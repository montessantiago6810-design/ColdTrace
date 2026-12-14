package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
	"github.com/montessantiago6810-design/coldtrace/internal/pipeline"
)

// fakePipeline serves fixed health per organization and keeps dead jobs.
type fakePipeline struct {
	mu     sync.Mutex
	health map[uuid.UUID]pipeline.Health
	dead   map[int64]uuid.UUID // job → organization
	asked  []time.Time
}

func (f *fakePipeline) Health(_ context.Context, org uuid.UUID, now time.Time, _ pipeline.Policy) (pipeline.Health, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, now)
	h := f.health[org]
	h.GeneratedAt = now
	return h, nil
}

func (f *fakePipeline) Requeue(_ context.Context, org uuid.UUID, id int64, extra int, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.dead[id]
	switch {
	case !ok && id == 99:
		return jobs.ErrNotDead
	case !ok && id == 98:
		return jobs.ErrNoAttemptsLeft
	case !ok || o != org:
		return jobs.ErrNotFound
	case extra != RequeueAttempts:
		return jobs.ErrNotFound
	}
	delete(f.dead, id)
	return nil
}

func TestPipelineHealthRoute(t *testing.T) {
	fp := &fakePipeline{dead: map[int64]uuid.UUID{}}
	e := newEnvWith(t, false, func(o *Options) { o.Pipeline = fp })
	fp.dead[7] = e.orgID("nordic")
	now := time.Now().UTC()
	lag := 1500 * time.Millisecond
	last := now.Add(-40 * time.Minute)
	fp.health = map[uuid.UUID]pipeline.Health{
		e.orgID("nordic"): {
			Ingest: pipeline.Ingest{LiveReadings: 40, LagP50: &lag, LagP95: &lag,
				Hours: []pipeline.HourCounts{{Hour: now.Truncate(time.Hour), Received: 41, Inserted: 39, Duplicates: 1, Dropped: 1}}},
			Jobs: pipeline.Jobs{Dead: 1, RecentDead: []pipeline.DeadJob{{ID: 7, Kind: "notify", Event: "alert.opened", Attempts: 8,
				LastError: "smtp down", CreatedAt: now, FinishedAt: now}}},
			Devices: pipeline.Devices{Watched: 2, StaleCount: 1, Stale: []pipeline.StaleDevice{{DeviceID: uuid.New(), Serial: "SN-9",
				ShipmentID: uuid.New(), ShipmentReference: "SHP-9", LastReadingAt: &last}}},
		},
	}
	dana, sam, devi, ari, quinn, fran := e.login(t, "dana@nordic.test"), e.login(t, "sam@nordic.test"), e.login(t, "devi@nordic.test"),
		e.login(t, "ari@nordic.test"), e.login(t, "quinn@nordic.test"), e.login(t, "fran@fresh.test")

	for _, c := range []*client{dana, sam, devi} {
		rr := e.do(t, c, http.MethodGet, "/api/v1/orgs/nordic/pipeline", nil)
		want(t, rr, http.StatusOK, "")
		if rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("pipeline health may be cached")
		}
		got := decode[PipelineJSON](t, rr)
		if got.Status != pipeline.StatusWarning || len(got.Checks) != 6 || got.Ingest.LagP95Ms == nil || *got.Ingest.LagP95Ms != 1500 ||
			got.Ingest.Last24h != (PipelineCountsJSON{Received: 41, Inserted: 39, Duplicates: 1, Dropped: 1}) ||
			len(got.Jobs.RecentDead) != 1 || got.Jobs.RecentDead[0].Event != "alert.opened" ||
			got.Devices.StaleCount != 1 || got.Devices.Stale[0].ShipmentReference != "SHP-9" || got.Policy.StaleAfterSeconds != 900 {
			t.Fatalf("%+v", got)
		}
	}
	for _, c := range []*client{ari, quinn} {
		want(t, e.do(t, c, http.MethodGet, "/api/v1/orgs/nordic/pipeline", nil), http.StatusForbidden, "forbidden")
	}
	want(t, e.do(t, fran, http.MethodGet, "/api/v1/orgs/nordic/pipeline", nil), http.StatusNotFound, "not_found")
	want(t, e.do(t, nil, http.MethodGet, "/api/v1/orgs/nordic/pipeline", nil), http.StatusUnauthorized, "unauthenticated")
	// An organization with nothing going on.
	rr := e.do(t, fran, http.MethodGet, "/api/v1/orgs/fresh/pipeline", nil)
	if got := decode[PipelineJSON](t, rr); got.Status != pipeline.StatusOK || got.Jobs.RecentDead == nil || got.Devices.Stale == nil ||
		got.Ingest.Hours == nil || !strings.Contains(rr.Body.String(), `"lagP95Ms":null`) {
		t.Fatalf("fresh %s", rr.Body)
	}
	for _, at := range fp.asked {
		if at.Nanosecond() != 0 || at.Location() != time.UTC {
			t.Fatalf("clock %v", at)
		}
	}
}

func TestPipelineRetryRoute(t *testing.T) {
	fp := &fakePipeline{dead: map[int64]uuid.UUID{}}
	e := newEnvWith(t, false, func(o *Options) { o.Pipeline = fp })
	fp.dead[7] = e.orgID("nordic")
	fp.dead[8] = e.orgID("fresh")
	sam, dana, devi := e.login(t, "sam@nordic.test"), e.login(t, "dana@nordic.test"), e.login(t, "devi@nordic.test")
	path := "/api/v1/orgs/nordic/pipeline/jobs/7/retry"

	for _, c := range []*client{dana, devi} {
		want(t, e.do(t, c, http.MethodPost, path, nil), http.StatusForbidden, "forbidden")
	}
	noCSRF := &client{cookie: sam.cookie}
	want(t, e.do(t, noCSRF, http.MethodPost, path, nil), http.StatusForbidden, "csrf_failed")
	want(t, e.do(t, sam, http.MethodGet, path, nil), http.StatusMethodNotAllowed, "")

	// Another organization's job, malformed and unknown IDs: 404.
	for _, p := range []string{"/api/v1/orgs/nordic/pipeline/jobs/8/retry", "/api/v1/orgs/nordic/pipeline/jobs/x/retry",
		"/api/v1/orgs/nordic/pipeline/jobs/-1/retry", "/api/v1/orgs/nordic/pipeline/jobs/12345/retry"} {
		want(t, e.do(t, sam, http.MethodPost, p, nil), http.StatusNotFound, "not_found")
	}
	if _, still := fp.dead[8]; !still {
		t.Fatal("another organization's job was requeued")
	}
	rr := e.do(t, sam, http.MethodPost, path, nil)
	want(t, rr, http.StatusOK, "")
	if got := decode[RequeueJSON](t, rr); got.ID != 7 || got.Status != jobs.StatusQueued {
		t.Fatalf("%+v", got)
	}
	want(t, e.do(t, sam, http.MethodPost, "/api/v1/orgs/nordic/pipeline/jobs/99/retry", nil), http.StatusConflict, "job_not_dead")
	want(t, e.do(t, sam, http.MethodPost, "/api/v1/orgs/nordic/pipeline/jobs/98/retry", nil), http.StatusConflict, "no_attempts_left")
}
