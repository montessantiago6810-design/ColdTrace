// Package api wires the HTTP routes served by cmd/api.
package api

import (
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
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
	// LoginLimiter defaults to 10 failures per email per 15 minutes.
	LoginLimiter *auth.LoginLimiter

	// Backfill enables POST /api/v1/ingest/backfill for gateways.
	Backfill ingest.BackfillStore
	// BackfillConcurrency bounds concurrent batch writes (default 4).
	BackfillConcurrency int
	// Now is the server clock (default time.Now).
	Now func() time.Time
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

	return httpx.RequestID(httpx.AccessLog(logger)(mux))
}

func registerIdentityRoutes(mux *http.ServeMux, opts Options, logger *slog.Logger) {
	limiter := opts.LoginLimiter
	if limiter == nil {
		limiter = auth.NewLoginLimiter(10, 15*time.Minute, nil)
	}
	mw := auth.NewMiddleware(opts.Auth, opts.Cookie, logger)
	ih := &identityHandlers{svc: opts.Auth, cookie: opts.Cookie, limiter: limiter, members: opts.Members, logger: logger}

	// session wraps a handler that needs a signed-in caller; org adds the
	// organization scope and a permission check.
	session := func(h http.HandlerFunc) http.Handler { return mw.RequireSession(h) }
	org := func(perm auth.Permission, h http.HandlerFunc) http.Handler {
		return mw.RequireSession(mw.OrgScope(auth.Require(perm, h)))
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
}
