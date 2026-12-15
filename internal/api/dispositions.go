package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// DispositionJSON is a recorded QA disposition. RecordIntact says whether
// RecordSHA256 still matches the fields as read.
type DispositionJSON struct {
	ID                uuid.UUID      `json:"id"`
	CaseID            uuid.UUID      `json:"caseId"`
	Decision          cases.Decision `json:"decision"`
	Rationale         string         `json:"rationale"`
	SnapshotSHA256    string         `json:"snapshotSha256"`
	ReauthenticatedAt time.Time      `json:"reauthenticatedAt"`
	DecidedBy         uuid.UUID      `json:"decidedBy"`
	DecidedByName     string         `json:"decidedByName"`
	DecidedAt         time.Time      `json:"decidedAt"`
	RecordSHA256      string         `json:"recordSha256"`
	RecordIntact      bool           `json:"recordIntact"`
}

func dispositionJSON(d cases.Disposition) DispositionJSON {
	return DispositionJSON{
		ID: d.ID, CaseID: d.CaseID, Decision: d.Decision, Rationale: d.Rationale, SnapshotSHA256: d.SnapshotSHA256,
		ReauthenticatedAt: d.ReauthenticatedAt, DecidedBy: d.DecidedBy, DecidedByName: d.DecidedByName, DecidedAt: d.DecidedAt,
		RecordSHA256: d.RecordSHA256, RecordIntact: d.Intact(),
	}
}

// dispositionRequest is the body of POST /cases/{id}/disposition. Password
// is the step-up: the reviewer's own password, checked again right before
// the record is written. It is never logged or stored.
type dispositionRequest struct {
	Decision       string `json:"decision"`
	Rationale      string `json:"rationale"`
	SnapshotSHA256 string `json:"snapshotSha256"`
	Password       string `json:"password"`
}

// stepUpHint is the validation message for a missing step-up password.
const stepUpHint = "re-enter your password to sign the decision"

type dispositionHandlers struct {
	svc     *cases.Service
	auth    *auth.Service
	limiter *auth.LoginLimiter
	now     func() time.Time
	logger  *slog.Logger
}

func (h *dispositionHandlers) get(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	d, err := h.svc.Disposition(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, dispositionJSON(d))
}

// create records the case's one disposition. Failed step-ups count
// against the same limiter as sign-ins, keyed by user, so a stolen session
// cannot be used to guess the password here.
func (h *dispositionHandlers) create(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	p, _ := auth.PrincipalFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	var req dispositionRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Password == "" {
		httpx.WriteValidation(w, r, map[string]string{"password": stepUpHint})
		return
	}
	key := "step-up:" + p.UserID.String()
	if allowed, wait := h.limiter.Allowed(key); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpx.WriteError(w, r, http.StatusTooManyRequests, "too_many_attempts", "too many wrong passwords; try again later")
		return
	}
	stepUp := func(ctx context.Context) error { return h.auth.Reauthenticate(ctx, p, req.Password) }
	d, err := h.svc.Dispose(r.Context(), mem.OrgID, p.UserID, id, cases.NewDisposition{
		Decision: cases.Decision(req.Decision), Rationale: req.Rationale, SnapshotSHA256: req.SnapshotSHA256,
	}, stepUp)
	if errors.Is(err, cases.ErrStepUpFailed) && errors.Is(err, auth.ErrInvalidCredentials) {
		h.limiter.Failed(key)
		h.logger.WarnContext(r.Context(), "disposition step-up refused",
			slog.String("org_id", mem.OrgID.String()), slog.String("case_id", id.String()), slog.String("by", p.UserID.String()))
		httpx.WriteError(w, r, http.StatusForbidden, "reauthentication_failed", "the password is wrong; the decision was not recorded")
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.limiter.Succeeded(key)
	h.logger.InfoContext(r.Context(), "case disposition recorded",
		slog.String("org_id", mem.OrgID.String()), slog.String("case_id", id.String()), slog.String("decision", string(d.Decision)),
		slog.String("record_sha256", d.RecordSHA256), slog.String("by", p.UserID.String()))
	httpx.WriteJSON(w, http.StatusCreated, dispositionJSON(d))
}

// report returns the shipment report of a case as CSV, computed from the
// verified snapshot (and the disposition, when there is one).
func (h *dispositionHandlers) report(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	id, ok := pathID(w, r, "case")
	if !ok {
		return
	}
	d, err := h.svc.Get(r.Context(), mem.OrgID, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var disp *cases.Disposition
	switch x, err := h.svc.Disposition(r.Context(), mem.OrgID, id); {
	case err == nil:
		disp = &x
	case errors.Is(err, cases.ErrNoDisposition), errors.Is(err, cases.ErrDispositionsDisabled):
	default:
		h.fail(w, r, err)
		return
	}
	rep, err := cases.BuildReport(d, disp, h.now())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var buf bytes.Buffer
	if err := cases.WriteReportCSV(&buf, rep); err != nil {
		h.fail(w, r, err)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/csv; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Disposition", `attachment; filename="`+d.Reference()+`-report.csv"`)
	hdr.Set("X-Snapshot-SHA256", d.SnapshotSHA256)
	hdr.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (h *dispositionHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var verr *cases.ValidationError
	switch {
	case errors.As(err, &verr):
		httpx.WriteValidation(w, r, verr.Fields)
	case errors.Is(err, cases.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "case not found")
	case errors.Is(err, cases.ErrNoDisposition):
		httpx.WriteError(w, r, http.StatusNotFound, "no_disposition", "the case has no disposition yet")
	case errors.Is(err, cases.ErrDispositionExists):
		httpx.WriteError(w, r, http.StatusConflict, "disposition_exists", "the case already has its disposition")
	case errors.Is(err, cases.ErrSnapshotMismatch):
		httpx.WriteError(w, r, http.StatusConflict, "snapshot_mismatch", "the decision names another evidence snapshot than the case's")
	case errors.Is(err, cases.ErrSnapshotUnverified):
		httpx.WriteError(w, r, http.StatusConflict, "snapshot_not_verified", "the evidence snapshot does not match its hash")
	case errors.Is(err, cases.ErrDispositionsDisabled):
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "dispositions_disabled", "dispositions are not configured")
	default:
		h.logger.ErrorContext(r.Context(), "disposition request", slog.Any("error", err))
		httpx.WriteError(w, r, http.StatusInternalServerError, "internal", "disposition request failed")
	}
}
