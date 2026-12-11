package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/live"
)

// LiveChannel is the PostgreSQL NOTIFY channel written by the
// coldtrace_live_notify trigger (migration 00009).
const LiveChannel = "coldtrace_live"

// LiveListener feeds database change notices into a live.Hub.
type LiveListener struct {
	pool   *pgxpool.Pool
	hub    *live.Hub
	logger *slog.Logger
	// Backoff after a lost connection (default 1 s, doubling to 30 s).
	minBackoff, maxBackoff time.Duration
}

// NewLiveListener returns a listener; logger nil discards.
func NewLiveListener(pool *pgxpool.Pool, hub *live.Hub, logger *slog.Logger) *LiveListener {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &LiveListener{pool: pool, hub: hub, logger: logger, minBackoff: time.Second, maxBackoff: 30 * time.Second}
}

type liveNotice struct {
	Org  uuid.UUID `json:"org"`
	Kind live.Kind `json:"kind"`
	ID   uuid.UUID `json:"id"`
}

// ParseLiveNotice decodes a coldtrace_live payload.
func ParseLiveNotice(payload string) (live.Notice, error) {
	var n liveNotice
	if err := json.Unmarshal([]byte(payload), &n); err != nil {
		return live.Notice{}, fmt.Errorf("decode live notice: %w", err)
	}
	if n.Org == uuid.Nil || n.ID == uuid.Nil || !n.Kind.Valid() {
		return live.Notice{}, errors.New("decode live notice: missing org, id or kind")
	}
	return live.Notice{OrgID: n.Org, Kind: n.Kind, ID: n.ID}, nil
}

// Run listens until ctx ends. Notifications sent while the connection was
// down are lost, so every reconnect after the first is followed by a hub
// resync: subscribers refetch instead of trusting their screen.
func (l *LiveListener) Run(ctx context.Context) error {
	backoff := l.minBackoff
	first := true
	for {
		err := l.listen(ctx, func() {
			if !first {
				l.hub.Resync()
			}
			first = false
			backoff = l.minBackoff
		})
		if ctx.Err() != nil {
			return nil //nolint:nilerr // shutting down
		}
		l.logger.Warn("live listener disconnected", slog.Any("error", err), slog.Duration("retry_in", backoff))
		// Anything that changes while we are away is covered by the resync
		// after reconnecting, but tell open streams now as well.
		l.hub.Resync()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, l.maxBackoff)
	}
}

func (l *LiveListener) listen(ctx context.Context, connected func()) error {
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire: %w", err)
	}
	// The connection is in LISTEN state; never hand it back to the pool.
	defer func() { _ = conn.Hijack().Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "LISTEN "+LiveChannel); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	connected()
	for {
		msg, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("wait for notification: %w", err)
		}
		n, err := ParseLiveNotice(msg.Payload)
		if err != nil {
			l.logger.Warn("ignoring live notice", slog.Any("error", err))
			continue
		}
		l.hub.Publish(n)
	}
}
