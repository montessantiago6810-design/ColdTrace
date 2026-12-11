package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/live"
)

// Stream defaults.
const (
	DefaultStreamHeartbeat = 15 * time.Second
	DefaultStreamMaxAge    = 30 * time.Minute
	// streamRetryMs is the reconnect delay suggested to EventSource.
	streamRetryMs = 5000
	// streamWriteTimeout bounds each write to a slow or vanished client.
	streamWriteTimeout = 10 * time.Second
)

// StreamPermission is what a caller needs to open and keep a stream.
const StreamPermission = auth.PermShipmentsRead

// streamHandler serves GET /api/v1/orgs/{org}/stream: Server-Sent Events
// with change notices for one organization.
//
// Events:
//
//	ready      {"org": slug, "heartbeatSeconds": n}   once, first
//	change     {"kind": "alert|shipment|case", "id": uuid}
//	resync     {}   notices may have been lost: refetch everything
//	heartbeat  {"at": RFC 3339}   every heartbeatSeconds
//	end        {"reason": "session_ended|access_revoked|max_age|shutdown"}
//
// Every heartbeat re-checks the session and membership, so a sign-out, an
// expired session or a removed role ends the stream within one heartbeat.
type streamHandler struct {
	hub       *live.Hub
	auth      *auth.Service
	cookie    auth.CookieConfig
	heartbeat time.Duration
	maxAge    time.Duration
	now       func() time.Time
	logger    *slog.Logger
	// done closes when the server shuts down; open streams end so
	// http.Server.Shutdown does not wait for them.
	done <-chan struct{}
}

type sseWriter struct {
	w   http.ResponseWriter
	rc  *http.ResponseController
	seq int64
}

func (s *sseWriter) event(name string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encode %s event: %w", name, err)
	}
	// A client that does not read for streamWriteTimeout is dropped.
	_ = s.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	s.seq++
	if _, err := fmt.Fprintf(s.w, "id: %d\nevent: %s\ndata: %s\n\n", s.seq, name, b); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (h *streamHandler) serve(w http.ResponseWriter, r *http.Request) {
	mem, _ := auth.MembershipFrom(r.Context())
	rc := http.NewResponseController(w)

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Accel-Buffering", "no")
	hdr.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	sub := h.hub.Subscribe(mem.OrgID)
	defer sub.Close()

	out := &sseWriter{w: w, rc: rc}
	_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	if _, err := fmt.Fprintf(w, "retry: %d\n\n", streamRetryMs); err != nil {
		return
	}
	if err := out.event("ready", map[string]any{"org": mem.OrgSlug, "heartbeatSeconds": int(h.heartbeat / time.Second)}); err != nil {
		return
	}
	h.logger.DebugContext(r.Context(), "stream opened", slog.String("org_id", mem.OrgID.String()))

	ticker := time.NewTicker(h.heartbeat)
	defer ticker.Stop()
	expire := time.NewTimer(h.maxAge)
	defer expire.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.done:
			_ = out.event("end", map[string]string{"reason": "shutdown"})
			return
		case <-expire.C:
			// Long-lived streams reconnect now and then, so they pick up
			// session changes even when heartbeats are disabled upstream.
			_ = out.event("end", map[string]string{"reason": "max_age"})
			return
		case <-sub.Ready():
			for _, n := range sub.Drain() {
				var err error
				if n.Kind == live.KindResync {
					err = out.event("resync", struct{}{})
				} else {
					err = out.event("change", n)
				}
				if err != nil {
					return
				}
			}
		case <-ticker.C:
			if reason := h.recheck(r); reason != "" {
				_ = out.event("end", map[string]string{"reason": reason})
				return
			}
			if err := out.event("heartbeat", map[string]string{"at": h.now().UTC().Format(time.RFC3339)}); err != nil {
				return
			}
		}
	}
}

// recheck returns why the stream must end, or "" to keep it open. A
// failed lookup (database hiccup) keeps the stream: the next heartbeat
// tries again.
func (h *streamHandler) recheck(r *http.Request) string {
	c, err := r.Cookie(h.cookie.Name())
	if err != nil {
		return "session_ended"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	p, err := h.auth.Authenticate(ctx, c.Value)
	if errors.Is(err, auth.ErrNoSession) {
		return "session_ended"
	}
	if err != nil {
		h.logger.WarnContext(r.Context(), "stream session check", slog.Any("error", err))
		return ""
	}
	mem, err := h.auth.Membership(ctx, p, r.PathValue("org"))
	if errors.Is(err, auth.ErrNotMember) {
		return "access_revoked"
	}
	if err != nil {
		h.logger.WarnContext(r.Context(), "stream membership check", slog.Any("error", err))
		return ""
	}
	if !auth.Allows(mem.Roles, StreamPermission) {
		return "access_revoked"
	}
	return ""
}

// streamSettings fills defaults for Options.
func streamSettings(opts Options) (heartbeat, maxAge time.Duration) {
	heartbeat, maxAge = opts.StreamHeartbeat, opts.StreamMaxAge
	if heartbeat <= 0 {
		heartbeat = DefaultStreamHeartbeat
	}
	if maxAge <= 0 {
		maxAge = DefaultStreamMaxAge
	}
	return heartbeat, maxAge
}
