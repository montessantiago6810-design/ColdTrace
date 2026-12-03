package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// CookieName is the session cookie. With Secure cookies the __Host- prefix
// pins it to this host and path "/".
const (
	CookieName       = "coldtrace_session"
	SecureCookieName = "__Host-coldtrace_session"
	CSRFHeader       = "X-CSRF-Token"
)

// CookieConfig controls the session cookie attributes.
type CookieConfig struct {
	// Secure marks the cookie Secure and uses the __Host- prefix. Only
	// local development over plain HTTP turns it off.
	Secure bool
}

// Name returns the cookie name for this configuration.
func (c CookieConfig) Name() string {
	if c.Secure {
		return SecureCookieName
	}
	return CookieName
}

// SetCookie writes the session cookie: HttpOnly, SameSite=Lax, Path=/,
// expiring with the session.
func (c CookieConfig) SetCookie(w http.ResponseWriter, token string, expires time.Time) {
	// Secure is configurable only so local HTTP development works; config
	// refuses Secure=false in staging and production.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: see above
		Name: c.Name(), Value: token, Path: "/", Expires: expires,
		MaxAge: int(time.Until(expires).Seconds()), HttpOnly: true, Secure: c.Secure, SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookie removes the session cookie.
func (c CookieConfig) ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure as in SetCookie
		Name: c.Name(), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: c.Secure, SameSite: http.SameSiteLaxMode,
	})
}

type principalKey struct{}
type membershipKey struct{}

// PrincipalFrom returns the authenticated caller stored by Middleware.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// MembershipFrom returns the organization membership stored by OrgScope.
func MembershipFrom(ctx context.Context) (Membership, bool) {
	m, ok := ctx.Value(membershipKey{}).(Membership)
	return m, ok
}

// Middleware builds the HTTP guards around a Service.
type Middleware struct {
	svc    *Service
	cookie CookieConfig
	logger *slog.Logger
}

// NewMiddleware returns guards that read the cookie described by cookie.
func NewMiddleware(svc *Service, cookie CookieConfig, logger *slog.Logger) *Middleware {
	return &Middleware{svc: svc, cookie: cookie, logger: logger}
}

// RequireSession rejects requests without a live session (401) and, for
// methods that change state, requests whose X-CSRF-Token does not match the
// session (403). The principal is stored in the request context.
func (m *Middleware) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(m.cookie.Name())
		if err != nil {
			httpx.WriteError(w, r, http.StatusUnauthorized, "unauthenticated", "sign in first")
			return
		}
		p, err := m.svc.Authenticate(r.Context(), c.Value)
		if err != nil {
			if !errors.Is(err, ErrNoSession) {
				m.logger.ErrorContext(r.Context(), "authenticate session", slog.Any("error", err))
				httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "session lookup failed")
				return
			}
			m.cookie.ClearCookie(w)
			httpx.WriteError(w, r, http.StatusUnauthorized, "unauthenticated", "session expired or signed out")
			return
		}
		if !safeMethod(r.Method) && !p.CheckCSRF(r.Header.Get(CSRFHeader)) {
			httpx.WriteError(w, r, http.StatusForbidden, "csrf_failed", "missing or invalid "+CSRFHeader+" header")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

// OrgScope resolves the {org} path value to the caller's membership. Non-
// members get the same 404 as an unknown organization, so organization
// slugs cannot be probed. Use inside RequireSession.
func (m *Middleware) OrgScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFrom(r.Context())
		if !ok {
			httpx.WriteError(w, r, http.StatusUnauthorized, "unauthenticated", "sign in first")
			return
		}
		mem, err := m.svc.Membership(r.Context(), p, r.PathValue("org"))
		switch {
		case errors.Is(err, ErrNotMember):
			httpx.WriteError(w, r, http.StatusNotFound, "not_found", "organization not found")
			return
		case err != nil:
			m.logger.ErrorContext(r.Context(), "load membership", slog.Any("error", err))
			httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "membership lookup failed")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), membershipKey{}, mem)))
	})
}

// Require returns 403 unless the caller's roles in the scoped organization
// grant perm. Use inside OrgScope.
func Require(perm Permission, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mem, ok := MembershipFrom(r.Context())
		if !ok || !Allows(mem.Roles, perm) {
			httpx.WriteError(w, r, http.StatusForbidden, "forbidden", "your role does not allow this action")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}
