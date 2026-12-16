package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// userLimiter applies RateLimits to signed-in callers.
type userLimiter struct {
	all    *httpx.RateLimiter
	writes *httpx.RateLimiter
	logger *slog.Logger
}

func newUserLimiter(l RateLimits, now func() time.Time, logger *slog.Logger) *userLimiter {
	return &userLimiter{
		all:    httpx.NewRateLimiter(limitOrDefault(l.PerUser, DefaultRequestsPerUser), time.Minute, now),
		writes: httpx.NewRateLimiter(limitOrDefault(l.WritesPerUser, DefaultWritesPerUser), time.Minute, now),
		logger: logger,
	}
}

// wrap must run inside auth.Middleware.RequireSession.
func (u *userLimiter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			httpx.WriteError(w, r, http.StatusUnauthorized, "unauthenticated", "sign in first")
			return
		}
		key := p.UserID.String()
		allowed, wait := u.all.Allow(key)
		if allowed && !safeMethod(r.Method) {
			allowed, wait = u.writes.Allow(key)
		}
		if !allowed {
			u.logger.WarnContext(r.Context(), "rate limited", slog.String("user_id", key), slog.String("method", r.Method))
			httpx.WriteRateLimited(w, r, wait)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}
