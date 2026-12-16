package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/ai/aitest"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// recordingMux lists every pattern the API registers.
type recordingMux struct{ patterns []string }

func (m *recordingMux) Handle(pattern string, _ http.Handler) {
	m.patterns = append(m.patterns, pattern)
}
func (m *recordingMux) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
}

// Routes reachable without a session, and routes that need a session but
// no organization. Every other route must be organization scoped.
var (
	publicRoutes      = map[string]bool{"POST /api/v1/auth/login": true}
	sessionOnlyRoutes = map[string]bool{"GET /api/v1/auth/session": true, "POST /api/v1/auth/logout": true}
)

// auditEnv enables every optional route group and adds one account per
// organization that holds every role, so a refusal can only come from the
// organization scope, never from a missing permission.
func auditEnv(t *testing.T) (*env, []string) {
	t.Helper()
	var opts Options
	e := newEnvWith(t, false, func(o *Options) {
		o.Drafts = ai.NewDraftService(o.Cases, aitest.NewStore(), ai.Settings{Model: ai.Mock{}, Timeout: time.Second})
		o.Filters = ai.NewFilterService(ai.FilterSettings{Model: ai.Mock{}, Timeout: time.Second})
		o.Pipeline = &fakePipeline{dead: map[int64]uuid.UUID{}}
		o.RateLimits = RateLimits{PerUser: -1, WritesPerUser: -1}
		opts = *o
	})
	e.auth.AddUser("omni@nordic.test", "Omni N", pw, map[string][]auth.Role{"nordic": auth.Roles})
	e.auth.AddUser("omni@fresh.test", "Omni F", pw, map[string][]auth.Role{"fresh": auth.Roles})

	rec := &recordingMux{}
	registerIdentityRoutes(rec, opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return e, rec.patterns
}

var pathParam = regexp.MustCompile(`\{([a-z]+)\}`)

// concrete fills a route pattern: {org} with slug, any other parameter with
// a well-formed identifier that exists nowhere.
func concrete(pattern, slug string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	path = pathParam.ReplaceAllStringFunc(path, func(p string) string {
		if p == "{org}" {
			return slug
		}
		if p == "{id}" || p == "{draft}" || p == "{assignment}" {
			return uuid.NewString()
		}
		return "1"
	})
	return method, path
}

// TestEveryRouteIsClassified fails when a route is added that is neither
// public, session-only nor scoped to an organization.
func TestEveryRouteIsClassified(t *testing.T) {
	_, patterns := auditEnv(t)
	if len(patterns) < 40 {
		t.Fatalf("only %d routes recorded: %v", len(patterns), patterns)
	}
	seen := map[string]bool{}
	for _, p := range patterns {
		if seen[p] {
			t.Errorf("route registered twice: %s", p)
		}
		seen[p] = true
		if publicRoutes[p] || sessionOnlyRoutes[p] {
			continue
		}
		_, path, _ := strings.Cut(p, " ")
		if !strings.HasPrefix(path, "/api/v1/orgs/{org}/") {
			t.Errorf("route %s is not under /api/v1/orgs/{org}/: scope it or classify it in this test", p)
		}
	}
	for p := range publicRoutes {
		if !seen[p] {
			t.Errorf("classified route %s no longer exists", p)
		}
	}
	for p := range sessionOnlyRoutes {
		if !seen[p] {
			t.Errorf("classified route %s no longer exists", p)
		}
	}
}

// TestEveryRouteNeedsASession: without the session cookie every route but
// sign-in answers 401, before reading anything.
func TestEveryRouteNeedsASession(t *testing.T) {
	e, patterns := auditEnv(t)
	for _, p := range patterns {
		if publicRoutes[p] {
			continue
		}
		method, path := concrete(p, "nordic")
		rr := e.do(t, nil, method, path, nil)
		if rr.Code != http.StatusUnauthorized || code(t, rr) != "unauthenticated" {
			t.Errorf("%s %s anonymous: %d %s", method, path, rr.Code, rr.Body)
		}
	}
	// The gateway backfill route authenticates devices by signature.
	rr := e.do(t, nil, http.MethodPost, "/api/v1/ingest/backfill", map[string]any{})
	if rr.Code != http.StatusNotFound && rr.Code != http.StatusUnauthorized {
		t.Errorf("backfill unsigned: %d %s", rr.Code, rr.Body)
	}
}

// TestEveryOrgRouteHidesOtherOrganizations: a caller holding every role in
// one organization gets the same 404 for another organization and for one
// that does not exist, on every scoped route, reads and writes alike, and
// nothing in the other organization changes.
func TestEveryOrgRouteHidesOtherOrganizations(t *testing.T) {
	e, patterns := auditEnv(t)
	callers := map[string]*client{"nordic": e.login(t, "omni@nordic.test"), "fresh": e.login(t, "omni@fresh.test")}
	other := map[string]string{"nordic": "fresh", "fresh": "nordic"}

	devicesBefore := e.devs.Count()
	scoped := 0
	for _, p := range patterns {
		if publicRoutes[p] || sessionOnlyRoutes[p] {
			continue
		}
		scoped++
		for home, c := range callers {
			for _, target := range []string{other[home], "no-such-org"} {
				method, path := concrete(p, target)
				rr := e.do(t, c, method, path, nil)
				if rr.Code != http.StatusNotFound || code(t, rr) != "not_found" ||
					!strings.Contains(rr.Body.String(), "organization not found") {
					t.Errorf("%s member %s %s: %d %s", home, method, path, rr.Code, rr.Body)
				}
			}
		}
	}
	if scoped < 40 {
		t.Fatalf("only %d scoped routes checked", scoped)
	}
	if n := e.devs.Count(); n != devicesBefore {
		t.Fatalf("devices changed: %d → %d", devicesBefore, n)
	}
}

func TestSecurityHeadersOnAPIResponses(t *testing.T) {
	e := newEnv(t, false)
	for _, path := range []string{"/api/v1/health", "/api/v1/orgs/nordic/devices", "/no-such-route"} {
		rr := e.do(t, nil, http.MethodGet, path, nil)
		for k, v := range httpx.APISecurityHeaders {
			if got := rr.Header().Get(k); got != v {
				t.Errorf("%s: %s = %q", path, k, got)
			}
		}
	}
}

func TestOversizedBodiesAreRefusedBeforeAuth(t *testing.T) {
	e := newEnv(t, false)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(strings.Repeat(" ", httpx.MaxRequestBody+1)))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge || code(t, rr) != "body_too_large" {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestPerUserRateLimits(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	e := newEnvWith(t, false, func(o *Options) {
		o.RateLimits = RateLimits{PerUser: 5, WritesPerUser: 2}
		o.Now = func() time.Time { return now }
	})
	dana, ari := e.login(t, "dana@nordic.test"), e.login(t, "ari@nordic.test")

	// Writes: two per minute, then 429 (counted before the role check, so
	// refused writes count too).
	for i := range 2 {
		rr := e.do(t, dana, http.MethodPost, "/api/v1/orgs/nordic/shipments/"+uuid.NewString()+"/start", map[string]any{"version": 1})
		if rr.Code == http.StatusTooManyRequests {
			t.Fatalf("write %d limited", i+1)
		}
	}
	rr := e.do(t, dana, http.MethodPost, "/api/v1/orgs/nordic/shipments/"+uuid.NewString()+"/start", map[string]any{"version": 1})
	if rr.Code != http.StatusTooManyRequests || code(t, rr) != "rate_limited" || rr.Header().Get("Retry-After") != "60" {
		t.Fatalf("third write: %d %q %s", rr.Code, rr.Header().Get("Retry-After"), rr.Body)
	}

	// Reads share the per-user budget of 5 (three used by the writes).
	for i := range 2 {
		if rr := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/shipments", nil); rr.Code != http.StatusOK {
			t.Fatalf("read %d: %d %s", i+1, rr.Code, rr.Body)
		}
	}
	if rr := e.do(t, dana, http.MethodGet, "/api/v1/auth/session", nil); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth request: %d", rr.Code)
	}

	// Another user has a budget of their own.
	if rr := e.do(t, ari, http.MethodGet, "/api/v1/orgs/nordic/shipments", nil); rr.Code != http.StatusOK {
		t.Fatalf("other user: %d", rr.Code)
	}

	// Anonymous requests are refused by the session check and use nothing.
	if rr := e.do(t, nil, http.MethodGet, "/api/v1/orgs/nordic/shipments", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", rr.Code)
	}

	// The next minute starts a new window.
	now = now.Add(time.Minute)
	if rr := e.do(t, dana, http.MethodGet, "/api/v1/orgs/nordic/shipments", nil); rr.Code != http.StatusOK {
		t.Fatalf("next window: %d %s", rr.Code, rr.Body)
	}
}
