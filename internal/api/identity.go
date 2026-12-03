package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

// MemberLister lists an organization's members (store.AuthStore).
type MemberLister interface {
	OrgMembers(ctx context.Context, orgID uuid.UUID) ([]store.Member, error)
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// SessionResponse describes the signed-in user. csrfToken is only present
// in the login response; clients keep it and send it in X-CSRF-Token.
type SessionResponse struct {
	User        UserJSON         `json:"user"`
	Memberships []MembershipJSON `json:"memberships"`
	ExpiresAt   time.Time        `json:"expiresAt"`
	CSRFToken   string           `json:"csrfToken,omitempty"`
}

// UserJSON is a user in API responses.
type UserJSON struct {
	ID          uuid.UUID `json:"id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"displayName"`
}

// MembershipJSON is one organization the user belongs to.
type MembershipJSON struct {
	OrgID       uuid.UUID         `json:"orgId"`
	OrgSlug     string            `json:"orgSlug"`
	OrgName     string            `json:"orgName"`
	Roles       []auth.Role       `json:"roles"`
	Permissions []auth.Permission `json:"permissions"`
}

// MemberJSON is a row of GET /orgs/{org}/members.
type MemberJSON struct {
	UserID      uuid.UUID   `json:"userId"`
	Email       string      `json:"email"`
	DisplayName string      `json:"displayName"`
	Roles       []auth.Role `json:"roles"`
	Since       time.Time   `json:"since"`
}

type identityHandlers struct {
	svc     *auth.Service
	cookie  auth.CookieConfig
	limiter *auth.LoginLimiter
	members MemberLister
	logger  *slog.Logger
}

func (h *identityHandlers) login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	key := auth.NormalizeEmail(req.Email)
	if ok, wait := h.limiter.Allowed(key); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpx.WriteError(w, r, http.StatusTooManyRequests, "too_many_attempts", "too many failed sign-ins; try again later")
		return
	}
	issued, err := h.svc.Login(r.Context(), req.Email, req.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		h.limiter.Failed(key)
		httpx.WriteError(w, r, http.StatusUnauthorized, "invalid_credentials", "email or password is wrong")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "login", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "sign-in failed")
		return
	}
	h.limiter.Succeeded(key)
	h.cookie.SetCookie(w, issued.Token, issued.Principal.ExpiresAt)
	h.writeSession(w, r, issued.Principal, issued.CSRFToken, http.StatusOK)
}

func (h *identityHandlers) session(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	h.writeSession(w, r, p, "", http.StatusOK)
}

func (h *identityHandlers) logout(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	if err := h.svc.Logout(r.Context(), p); err != nil {
		h.logger.ErrorContext(r.Context(), "logout", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "sign-out failed")
		return
	}
	h.cookie.ClearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (h *identityHandlers) writeSession(w http.ResponseWriter, r *http.Request, p auth.Principal, csrf string, status int) {
	mems, err := h.svc.Memberships(r.Context(), p)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list memberships", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "membership lookup failed")
		return
	}
	out := SessionResponse{
		User:        UserJSON{ID: p.UserID, Email: p.Email, DisplayName: p.DisplayName},
		Memberships: make([]MembershipJSON, len(mems)),
		ExpiresAt:   p.ExpiresAt,
		CSRFToken:   csrf,
	}
	for i, m := range mems {
		out.Memberships[i] = MembershipJSON{
			OrgID: m.OrgID, OrgSlug: m.OrgSlug, OrgName: m.OrgName, Roles: m.Roles, Permissions: auth.PermissionsFor(m.Roles),
		}
	}
	httpx.WriteJSON(w, status, out)
}

func (h *identityHandlers) listMembers(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	rows, err := h.members.OrgMembers(r.Context(), mem.OrgID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list members", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "member lookup failed")
		return
	}
	out := make([]MemberJSON, len(rows))
	for i, m := range rows {
		out[i] = MemberJSON{UserID: m.UserID, Email: m.Email, DisplayName: m.DisplayName, Roles: m.Roles, Since: m.Since}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"members": out})
}
