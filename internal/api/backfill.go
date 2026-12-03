package api

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/httpx"
)

// DefaultBackfillConcurrency bounds the batches written at the same time.
const DefaultBackfillConcurrency = 4

type backfillHandler struct {
	store  ingest.BackfillStore
	now    func() time.Time
	slots  chan struct{}
	logger *slog.Logger
}

func newBackfillHandler(opts Options, logger *slog.Logger) *backfillHandler {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	n := opts.BackfillConcurrency
	if n <= 0 {
		n = DefaultBackfillConcurrency
	}
	return &backfillHandler{store: opts.Backfill, now: now, slots: make(chan struct{}, n), logger: logger}
}

// ServeHTTP handles POST /api/v1/ingest/backfill. The caller is a gateway
// device, not a user: it authenticates with an HMAC over the exact body
// (see ingest.Sign), so there is no session and no CSRF token.
func (h *backfillHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		httpx.WriteError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "send application/json")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ingest.MaxBackfillBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpx.WriteError(w, r, http.StatusRequestEntityTooLarge, "body_too_large", "split the backfill into smaller batches")
			return
		}
		httpx.WriteError(w, r, http.StatusBadRequest, "malformed_body", "could not read the request body")
		return
	}
	receivedAt := h.now()

	gw, ok := h.authenticate(w, r, body, receivedAt)
	if !ok {
		return
	}

	// Backpressure: a few batches at a time, the rest are told to retry.
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "busy", "too many backfill batches in progress; retry later")
		return
	}

	readings, indexes, rejected, err := ingest.ParseBackfill(gw.OrgID, body, receivedAt)
	var shape *ingest.ErrBatchShape
	if errors.As(err, &shape) {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid_batch", shape.Reason)
		return
	}
	total := len(readings) + len(rejected)
	res, err := ingest.StoreBackfill(r.Context(), h.store, gw.OrgID, total, readings, indexes, rejected)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "store backfill", slog.String("gateway_id", gw.ID.String()), slog.Any("error", err))
		w.Header().Set("Retry-After", "5")
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "storage_unavailable", "the batch was not stored; resend it unchanged")
		return
	}
	h.logger.InfoContext(r.Context(), "backfill stored",
		slog.String("org_id", gw.OrgID.String()), slog.String("gateway_id", gw.ID.String()),
		slog.Int("received", res.Received), slog.Int("inserted", res.Inserted),
		slog.Int("duplicates", res.Duplicates), slog.Int("rejected", len(res.Rejected)),
		slog.Int("dropped_revoked", res.DroppedRevoked))
	httpx.WriteJSON(w, http.StatusOK, res)
}

// authenticate verifies the signature headers. Every failure gets the same
// 401 so a caller cannot tell an unknown device from a wrong key.
func (h *backfillHandler) authenticate(w http.ResponseWriter, r *http.Request, body []byte, now time.Time) (ingest.Gateway, bool) {
	deny := func() (ingest.Gateway, bool) {
		httpx.WriteError(w, r, http.StatusUnauthorized, "invalid_signature", "the batch signature is missing, stale or wrong")
		return ingest.Gateway{}, false
	}
	req, err := ingest.ParseSignedRequest(r.Header.Get(ingest.HeaderDevice), r.Header.Get(ingest.HeaderTimestamp), r.Header.Get(ingest.HeaderSignature))
	if err != nil {
		return deny()
	}
	gw, found, err := h.store.Gateway(r.Context(), req.DeviceID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "look up backfill gateway", slog.Any("error", err))
		w.Header().Set("Retry-After", "5")
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "storage_unavailable", "the batch was not stored; resend it unchanged")
		return ingest.Gateway{}, false
	}
	if err := req.Verify(gw, found, body, now); err != nil {
		h.logger.WarnContext(r.Context(), "backfill signature refused", slog.String("device_id", req.DeviceID.String()))
		return deny()
	}
	return gw, true
}
