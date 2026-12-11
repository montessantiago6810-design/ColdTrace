package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/board"
)

// BoardStore reads the dispatcher board rows.
type BoardStore struct {
	pool *pgxpool.Pool
}

// NewBoardStore returns a store backed by pool.
func NewBoardStore(pool *pgxpool.Pool) *BoardStore {
	return &BoardStore{pool: pool}
}

// MaxBoardRows bounds the shipments on one board.
const MaxBoardRows = 500

// Rows returns every planned, in-transit and delivered shipment of org
// with its alert counts and the newest reading of the sensors assigned at
// now. The second result reports whether rows were cut at MaxBoardRows.
func (s *BoardStore) Rows(ctx context.Context, orgID uuid.UUID, now time.Time) ([]board.Row, bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id, s.reference, s.status, p.code, p.name, s.planned_start, s.planned_end, s.actual_start,
			coalesce(al.open_n, 0), coalesce(al.ack_n, 0), coalesce(al.max_level, 0), al.oldest_open,
			coalesce(sen.n, 0), lr.measured_at, lr.temp_c_milli,
			(SELECT count(*) FROM cases c WHERE c.org_id = s.org_id AND c.shipment_id = s.id)
		FROM shipments s
		JOIN product_profiles p ON p.org_id = s.org_id AND p.id = s.profile_id
		LEFT JOIN LATERAL (
			SELECT count(*) FILTER (WHERE a.status = 'open') AS open_n,
				count(*) FILTER (WHERE a.status = 'acknowledged') AS ack_n,
				max(a.escalation_level) FILTER (WHERE a.status = 'open') AS max_level,
				min(a.opened_at) FILTER (WHERE a.status = 'open') AS oldest_open
			FROM alerts a WHERE a.org_id = s.org_id AND a.shipment_id = s.id AND a.status <> 'resolved'
		) al ON true
		LEFT JOIN LATERAL (
			SELECT array_agg(da.device_id) AS devices, count(*) AS n
			FROM device_assignments da
			WHERE da.org_id = s.org_id AND da.shipment_id = s.id AND da.status = 'active' AND da.valid_during @> $2::timestamptz
		) sen ON true
		LEFT JOIN LATERAL (
			SELECT r.measured_at, r.temp_c_milli FROM readings r
			WHERE r.org_id = s.org_id AND r.device_id = ANY (sen.devices) AND r.measured_at <= $2
			ORDER BY r.measured_at DESC LIMIT 1
		) lr ON true
		WHERE s.org_id = $1 AND s.status IN ('planned', 'in_transit', 'delivered')
		ORDER BY s.planned_end, s.id
		LIMIT $3`, orgID, now, MaxBoardRows+1)
	if err != nil {
		return nil, false, fmt.Errorf("board rows: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (board.Row, error) {
		var r board.Row
		var maxLevel int16
		err := row.Scan(&r.ShipmentID, &r.Reference, &r.Status, &r.ProfileCode, &r.ProfileName, &r.PlannedStart, &r.PlannedEnd,
			&r.ActualStart, &r.OpenAlerts, &r.AcknowledgedAlerts, &maxLevel, &r.OldestOpenAlertAt,
			&r.ActiveSensors, &r.LastReadingAt, &r.LastTempCMilli, &r.Cases)
		r.MaxEscalation = maxLevel
		r.PlannedStart, r.PlannedEnd = r.PlannedStart.UTC(), r.PlannedEnd.UTC()
		r.ActualStart, r.OldestOpenAlertAt, r.LastReadingAt = utcPtr(r.ActualStart), utcPtr(r.OldestOpenAlertAt), utcPtr(r.LastReadingAt)
		return r, err
	})
	if err != nil {
		return nil, false, fmt.Errorf("board rows: %w", err)
	}
	if len(out) > MaxBoardRows {
		return out[:MaxBoardRows], true, nil
	}
	return out, false, nil
}
