// Package api wires the HTTP routes served by cmd/api.
package api

import (
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/board"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
	"github.com/montessantiago6810-design/coldtrace/internal/pipeline"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
)

// Options configures the API handler.
type Options struct {
	Logger  *slog.Logger
	Version string

	// Auth enables the session, organization and device routes. Without
	// it only the health check is served (no database configured).
	Auth    *auth.Service
	Cookie  auth.CookieConfig
	Members MemberLister
	Devices *devices.Service
	// Shipments enables the product profile and shipment routes.
	Shipments *shipments.Service
	// Alerts enables the alert list, detail, acknowledge and resolve routes.
	Alerts *alerts.Service
	// Cases enables the case file routes, the case report and (when the
	// service has a DispositionStore) QA dispositions.
	Cases *cases.Service
	// Drafts enables the facts envelope and AI summary draft routes of
	// case files (with Cases).
	Drafts *ai.DraftService
	// Filters enables POST /shipments/filter-suggestions (with Shipments).
	Filters *ai.FilterService
	// Board enables GET /board; BoardPolicy defaults to board.DefaultPolicy.
	Board       BoardSource
	BoardPolicy board.Policy
	// Live enables GET /stream (Server-Sent Events). StreamHeartbeat and
	// StreamMaxAge default to DefaultStreamHeartbeat/DefaultStreamMaxAge;
	// closing StreamsDone ends every open stream (server shutdown).
	Live            *live.Hub
	StreamHeartbeat time.Duration
	StreamMaxAge    time.Duration
	StreamsDone     <-chan struct{}
	// Pipeline enables GET /pipeline and POST /pipeline/jobs/{id}/retry;
	// PipelinePolicy defaults to pipeline.DefaultPolicy.
	Pipeline       PipelineSource
	PipelinePolicy pipeline.Policy
	// LoginLimiter defaults to 10 failures per email per 15 minutes.
	LoginLimiter *auth.LoginLimiter
	// RateLimits bounds requests per signed-in user (zero values take the
	// defaults, negative values turn a limit off).
	RateLimits RateLimits

	// Backfill enables POST /api/v1/ingest/backfill for gateways.
	Backfill ingest.BackfillStore
	// BackfillConcurrency bounds concurrent batch writes (default 4).
	BackfillConcurrency int
	// Now is the server clock (default time.Now).
	Now func() time.Time
}

// RateLimits are per-user request budgets per minute, counted after the
// session is verified (so they key on the user, not on the address: every
// dashboard request reaches the API from the dashboard server).
type RateLimits struct {
	// PerUser bounds all requests of one user (default DefaultRequestsPerUser).
	PerUser int
	// WritesPerUser bounds requests that change state: POST, PUT, PATCH
	// and DELETE (default DefaultWritesPerUser).
	WritesPerUser int
}

// Default per-user budgets per minute. A dashboard page load makes a few
// API calls; an operator clicking through the board stays far below them.
const (
	DefaultRequestsPerUser = 600
	DefaultWritesPerUser   = 120
)

func limitOrDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// HealthResponse is the body of GET /api/v1/health.
type HealthResponse struct {
	Status  string `json:"status"`
	Service string `json:"service"`
	Version string `json:"version"`
}

// NewHandler returns the API root handler with request IDs and access
// logging applied to every route.
func NewHandler(opts Options) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, HealthResponse{
			Status:  "ok",
			Service: "coldtrace-api",
			Version: version,
		})
	})

	if opts.Auth != nil {
		registerIdentityRoutes(mux, opts, logger)
	}
	if opts.Backfill != nil {
		mux.Handle("POST /api/v1/ingest/backfill", newBackfillHandler(opts, logger))
	}

	h := httpx.LimitBody(httpx.MaxRequestBody)(mux)
	h = httpx.SecurityHeaders(httpx.APISecurityHeaders)(h)
	return httpx.RequestID(httpx.AccessLog(logger)(h))
}

// router is the part of http.ServeMux the route registration uses, so tests
// can list every registered pattern (security_audit_test.go).
type router interface {
	Handle(pattern string, h http.Handler)
	HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request))
}

func registerIdentityRoutes(mux router, opts Options, logger *slog.Logger) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	limiter := opts.LoginLimiter
	if limiter == nil {
		limiter = auth.NewLoginLimiter(10, 15*time.Minute, nil)
	}
	mw := auth.NewMiddleware(opts.Auth, opts.Cookie, logger)
	ih := &identityHandlers{svc: opts.Auth, cookie: opts.Cookie, limiter: limiter, members: opts.Members, logger: logger}

	rl := newUserLimiter(opts.RateLimits, now, logger)

	// session wraps a handler that needs a signed-in caller; org adds the
	// organization scope and a permission check. Both count the request
	// against the caller's rate limits first.
	session := func(h http.HandlerFunc) http.Handler { return mw.RequireSession(rl.wrap(h)) }
	org := func(perm auth.Permission, h http.HandlerFunc) http.Handler {
		return mw.RequireSession(rl.wrap(mw.OrgScope(auth.Require(perm, h))))
	}

	mux.HandleFunc("POST /api/v1/auth/login", ih.login)
	mux.Handle("GET /api/v1/auth/session", session(ih.session))
	mux.Handle("POST /api/v1/auth/logout", session(ih.logout))
	if opts.Members != nil {
		mux.Handle("GET /api/v1/orgs/{org}/members", org(auth.PermMembersRead, ih.listMembers))
	}

	if opts.Devices != nil {
		dh := &deviceHandlers{svc: opts.Devices, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/devices", org(auth.PermDevicesRead, dh.list))
		mux.Handle("POST /api/v1/orgs/{org}/devices", org(auth.PermDevicesWrite, dh.register))
		mux.Handle("GET /api/v1/orgs/{org}/devices/{id}", org(auth.PermDevicesRead, dh.get))
		mux.Handle("POST /api/v1/orgs/{org}/devices/{id}/revoke", org(auth.PermDevicesWrite, dh.revoke))
	}

	if opts.Shipments != nil {
		sh := &shipmentHandlers{svc: opts.Shipments, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/profiles", org(auth.PermProfilesRead, sh.listProfiles))
		mux.Handle("POST /api/v1/orgs/{org}/profiles", org(auth.PermProfilesWrite, sh.createProfile))
		mux.Handle("GET /api/v1/orgs/{org}/profiles/{id}", org(auth.PermProfilesRead, sh.getProfile))
		mux.Handle("POST /api/v1/orgs/{org}/profiles/{id}/versions", org(auth.PermProfilesWrite, sh.addProfileVersion))

		mux.Handle("GET /api/v1/orgs/{org}/shipments", org(auth.PermShipmentsRead, sh.listShipments))
		mux.Handle("POST /api/v1/orgs/{org}/shipments", org(auth.PermShipmentsWrite, sh.createShipment))
		mux.Handle("GET /api/v1/orgs/{org}/shipments/{id}", org(auth.PermShipmentsRead, sh.getShipment))
		mux.Handle("POST /api/v1/orgs/{org}/shipments/{id}/start", org(auth.PermShipmentsWrite, sh.transition(shipments.ActionStart)))
		mux.Handle("POST /api/v1/orgs/{org}/shipments/{id}/deliver", org(auth.PermShipmentsWrite, sh.transition(shipments.ActionDeliver)))
		mux.Handle("POST /api/v1/orgs/{org}/shipments/{id}/cancel", org(auth.PermShipmentsWrite, sh.transition(shipments.ActionCancel)))
		mux.Handle("POST /api/v1/orgs/{org}/shipments/{id}/close", org(auth.PermShipmentsClose, sh.transition(shipments.ActionClose)))
		mux.Handle("POST /api/v1/orgs/{org}/shipments/{id}/assignments", org(auth.PermShipmentsWrite, sh.assign))
		mux.Handle("POST /api/v1/orgs/{org}/shipments/{id}/assignments/{assignment}/end", org(auth.PermShipmentsWrite, sh.endAssignment))
		mux.Handle("GET /api/v1/orgs/{org}/shipments/{id}/readings", org(auth.PermShipmentsRead, sh.readings))
		if opts.Filters != nil {
			fh := &filterHandlers{svc: opts.Filters, logger: logger}
			mux.Handle("POST /api/v1/orgs/{org}/shipments/filter-suggestions", org(auth.PermShipmentsRead, fh.suggest))
		}
	}

	if opts.Alerts != nil {
		ah := &alertHandlers{svc: opts.Alerts, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/alerts", org(auth.PermAlertsRead, ah.list))
		mux.Handle("GET /api/v1/orgs/{org}/alerts/{id}", org(auth.PermAlertsRead, ah.get))
		mux.Handle("POST /api/v1/orgs/{org}/alerts/{id}/acknowledge", org(auth.PermAlertsAcknowledge, ah.action(alerts.ActionAcknowledge)))
		mux.Handle("POST /api/v1/orgs/{org}/alerts/{id}/resolve", org(auth.PermAlertsResolve, ah.action(alerts.ActionResolve)))
	}

	if opts.Board != nil {
		policy := opts.BoardPolicy
		if policy.FreshWithin <= 0 || policy.StaleAfter < policy.FreshWithin {
			policy = board.DefaultPolicy
		}
		bh := &boardHandlers{src: opts.Board, policy: policy, now: now, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/board", org(auth.PermShipmentsRead, bh.get))
	}

	if opts.Live != nil {
		heartbeat, maxAge := streamSettings(opts)
		sh := &streamHandler{
			hub: opts.Live, auth: opts.Auth, cookie: opts.Cookie, heartbeat: heartbeat, maxAge: maxAge,
			now: now, logger: logger, done: opts.StreamsDone,
		}
		mux.Handle("GET /api/v1/orgs/{org}/stream", org(StreamPermission, sh.serve))
	}

	if opts.Pipeline != nil {
		policy := opts.PipelinePolicy
		if policy.LiveWindow <= 0 || policy.StaleAfter <= 0 {
			policy = pipeline.DefaultPolicy
		}
		ph := &pipelineHandlers{src: opts.Pipeline, policy: policy, now: now, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/pipeline", org(auth.PermPipelineRead, ph.get))
		mux.Handle("POST /api/v1/orgs/{org}/pipeline/jobs/{id}/retry", org(auth.PermPipelineManage, ph.retry))
	}

	if opts.Cases != nil {
		ch := &caseHandlers{svc: opts.Cases, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/cases", org(auth.PermCasesRead, ch.list))
		mux.Handle("POST /api/v1/orgs/{org}/cases", org(auth.PermCasesCreate, ch.create))
		mux.Handle("GET /api/v1/orgs/{org}/cases/{id}", org(auth.PermCasesRead, ch.get))
		mux.Handle("GET /api/v1/orgs/{org}/cases/{id}/snapshot", org(auth.PermCasesRead, ch.snapshot))
		disp := &dispositionHandlers{svc: opts.Cases, auth: opts.Auth, limiter: limiter, now: now, logger: logger}
		mux.Handle("GET /api/v1/orgs/{org}/cases/{id}/disposition", org(auth.PermCasesRead, disp.get))
		mux.Handle("POST /api/v1/orgs/{org}/cases/{id}/disposition", org(auth.PermCasesDispose, disp.create))
		mux.Handle("GET /api/v1/orgs/{org}/cases/{id}/report.csv", org(auth.PermCasesRead, disp.report))
		if opts.Drafts != nil {
			dh := &draftHandlers{svc: opts.Drafts, logger: logger}
			mux.Handle("GET /api/v1/orgs/{org}/cases/{id}/facts", org(auth.PermCasesRead, dh.facts))
			mux.Handle("GET /api/v1/orgs/{org}/cases/{id}/ai-drafts", org(auth.PermCasesRead, dh.list))
			mux.Handle("POST /api/v1/orgs/{org}/cases/{id}/ai-drafts", org(auth.PermSummariesRequest, dh.create))
			mux.Handle("POST /api/v1/orgs/{org}/cases/{id}/ai-drafts/{draft}/accept", org(auth.PermSummariesReview, dh.decide(ai.DecisionAccept)))
			mux.Handle("POST /api/v1/orgs/{org}/cases/{id}/ai-drafts/{draft}/dismiss", org(auth.PermSummariesReview, dh.decide(ai.DecisionDismiss)))
		}
	}
}
