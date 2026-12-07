package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// Assignment queries use plain pgx: sqlc cannot express the nullable
// bounds of a tstzrange as typed columns.

const assignmentColumns = `a.id, a.shipment_id, s.reference, a.device_id, d.serial, d.display_name,
	lower(a.valid_during), upper(a.valid_during), a.status, a.created_at, a.created_by, a.ended_at, a.ended_by`

const assignmentFrom = `device_assignments a
	JOIN shipments s ON s.org_id = a.org_id AND s.id = a.shipment_id
	JOIN devices d ON d.org_id = a.org_id AND d.id = a.device_id`

func scanAssignment(row pgx.Row) (shipments.Assignment, error) {
	var a shipments.Assignment
	var status string
	if err := row.Scan(&a.ID, &a.ShipmentID, &a.ShipmentReference, &a.DeviceID, &a.DeviceSerial, &a.DeviceName,
		&a.From, &a.To, &status, &a.CreatedAt, &a.CreatedBy, &a.EndedAt, &a.EndedBy); err != nil {
		return shipments.Assignment{}, err
	}
	a.Status = shipments.AssignmentStatus(status)
	a.From, a.CreatedAt = a.From.UTC(), a.CreatedAt.UTC()
	a.To, a.EndedAt = utcPtr(a.To), utcPtr(a.EndedAt)
	return a, nil
}

func collectAssignments(rows pgx.Rows) ([]shipments.Assignment, error) {
	defer rows.Close()
	out := []shipments.Assignment{}
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func listAssignments(ctx context.Context, q db.DBTX, orgID, shipmentID uuid.UUID) ([]shipments.Assignment, error) {
	rows, err := q.Query(ctx, `SELECT `+assignmentColumns+` FROM `+assignmentFrom+`
		WHERE a.org_id = $1 AND a.shipment_id = $2
		ORDER BY lower(a.valid_during), a.id`, orgID, shipmentID)
	if err != nil {
		return nil, fmt.Errorf("list assignments: %w", err)
	}
	out, err := collectAssignments(rows)
	if err != nil {
		return nil, fmt.Errorf("list assignments: %w", err)
	}
	return out, nil
}

// overlapping lists the device's active assignments that share an instant
// with [from, to).
func (s *ShipmentStore) overlapping(ctx context.Context, orgID, deviceID uuid.UUID, from time.Time, to *time.Time) ([]shipments.Assignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+assignmentColumns+` FROM `+assignmentFrom+`
		WHERE a.org_id = $1 AND a.device_id = $2 AND a.status = 'active'
		  AND a.valid_during && tstzrange($3, $4, '[)')
		ORDER BY lower(a.valid_during), a.id`, orgID, deviceID, from, to)
	if err != nil {
		return nil, fmt.Errorf("overlapping assignments: %w", err)
	}
	return collectAssignments(rows)
}

// Assign implements shipments.AssignmentStore.
func (s *ShipmentStore) Assign(ctx context.Context, p shipments.AssignParams) (shipments.Assignment, error) {
	var out shipments.Assignment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// FOR SHARE: a concurrent deliver/cancel (FOR UPDATE) waits for this
		// insert, then closes it with the others; a device revocation waits
		// as well.
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM shipments WHERE org_id = $1 AND id = $2 FOR SHARE`, p.OrgID, p.ShipmentID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return shipments.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock shipment: %w", err)
		}
		if !shipments.Status(status).AcceptsAssignments() {
			return shipments.ErrNotAssignable
		}
		var kind, devStatus string
		err = tx.QueryRow(ctx, `SELECT kind, status FROM devices WHERE org_id = $1 AND id = $2 FOR SHARE`, p.OrgID, p.DeviceID).Scan(&kind, &devStatus)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (kind != "sensor" || devStatus != "active")) {
			return shipments.ErrDeviceNotFound
		}
		if err != nil {
			return fmt.Errorf("lock device: %w", err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM device_assignments WHERE org_id = $1 AND shipment_id = $2`, p.OrgID, p.ShipmentID).Scan(&n); err != nil {
			return fmt.Errorf("count assignments: %w", err)
		}
		if n >= shipments.MaxAssignments {
			return &shipments.ValidationError{Fields: map[string]string{"deviceId": "a shipment has at most 50 assignments"}}
		}
		var id uuid.UUID
		err = tx.QueryRow(ctx, `INSERT INTO device_assignments (org_id, shipment_id, device_id, valid_during, created_at, created_by)
			VALUES ($1, $2, $3, tstzrange($4, $5, '[)'), $6, $7) RETURNING id`,
			p.OrgID, p.ShipmentID, p.DeviceID, p.From, p.To, p.At, p.By).Scan(&id)
		if err != nil {
			return fmt.Errorf("insert assignment: %w", err)
		}
		out, err = scanAssignment(tx.QueryRow(ctx, `SELECT `+assignmentColumns+` FROM `+assignmentFrom+` WHERE a.id = $1`, id))
		return err
	})
	if isExclusion(err, "device_assignments_no_overlap") {
		// The transaction is gone; read the winner(s) outside it.
		conflicts, qerr := s.overlapping(ctx, p.OrgID, p.DeviceID, p.From, p.To)
		if qerr != nil {
			conflicts = nil
		}
		return shipments.Assignment{}, &shipments.OverlapError{Conflicts: conflicts}
	}
	return out, err
}

func isExclusion(err error, name string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23P01" && pgErr.ConstraintName == name
}

// EndAssignment implements shipments.AssignmentStore.
func (s *ShipmentStore) EndAssignment(ctx context.Context, p shipments.EndAssignmentParams) (shipments.Assignment, error) {
	var out shipments.Assignment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := scanAssignment(tx.QueryRow(ctx, `SELECT `+assignmentColumns+` FROM `+assignmentFrom+`
			WHERE a.org_id = $1 AND a.shipment_id = $2 AND a.id = $3
			FOR UPDATE OF a`, p.OrgID, p.ShipmentID, p.AssignmentID))
		if errors.Is(err, pgx.ErrNoRows) {
			return shipments.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock assignment: %w", err)
		}
		next, ok := shipments.EndAt(cur, p.At)
		if !ok {
			return shipments.ErrAssignmentEnded
		}
		if _, err := tx.Exec(ctx, `UPDATE device_assignments
			SET status = $2, valid_during = tstzrange(lower(valid_during), $3, '[)'), ended_at = $4, ended_by = $5
			WHERE id = $1`, cur.ID, string(next.Status), next.To, p.At, p.By); err != nil {
			return fmt.Errorf("end assignment: %w", err)
		}
		out, err = scanAssignment(tx.QueryRow(ctx, `SELECT `+assignmentColumns+` FROM `+assignmentFrom+` WHERE a.id = $1`, cur.ID))
		return err
	})
	return out, err
}

// endOpenAssignments applies shipments.EndAt to every active assignment of
// the shipment that is still running at `at` (called inside Transition).
func endOpenAssignments(ctx context.Context, tx pgx.Tx, orgID, shipmentID, by uuid.UUID, at time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE device_assignments
		SET status = 'withdrawn', ended_at = $3, ended_by = $4
		WHERE org_id = $1 AND shipment_id = $2 AND status = 'active' AND lower(valid_during) >= $3`,
		orgID, shipmentID, at, by); err != nil {
		return fmt.Errorf("withdraw future assignments: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE device_assignments
		SET valid_during = tstzrange(lower(valid_during), $3, '[)'), ended_at = $3, ended_by = $4
		WHERE org_id = $1 AND shipment_id = $2 AND status = 'active'
		  AND (upper_inf(valid_during) OR upper(valid_during) > $3)`,
		orgID, shipmentID, at, by); err != nil {
		return fmt.Errorf("end open assignments: %w", err)
	}
	return nil
}

// rollupViews are the per-device rollups by bucket width (migration
// 00006): continuous aggregates with TimescaleDB, plain views without.
var rollupViews = map[time.Duration]string{
	time.Minute:      "readings_1m",
	15 * time.Minute: "readings_15m",
}

// ShipmentReadings implements shipments.AssignmentStore. Raw readings come
// oldest first; buckets start at multiples of the width since 2000-01-01
// UTC, the same boundaries as TimescaleDB's time_bucket.
//
// Buckets are read from the rollups where a whole bucket lies inside the
// window and inside one assignment period. Buckets cut by the window or by
// a period bound are computed from the raw readings of the part that
// belongs to the shipment, so a bucket never counts readings taken before
// the sensor was assigned or after it was taken off. Both parts carry sum
// and count, and a bucket split between two back-to-back periods of the
// same sensor is merged, so the result equals grouping the raw readings.
func (s *ShipmentStore) ShipmentReadings(ctx context.Context, p shipments.ReadingsParams) ([]shipments.ReadingPoint, error) {
	var rows pgx.Rows
	var err error
	if p.Bucket == 0 {
		rows, err = s.pool.Query(ctx, `SELECT r.device_id, r.measured_at, r.temp_c_milli, r.temp_c_milli, r.temp_c_milli,
				1, CASE WHEN r.door_open THEN 1 ELSE 0 END
			FROM device_assignments a
			JOIN readings r ON r.org_id = a.org_id AND r.device_id = a.device_id
			WHERE a.org_id = $1 AND a.shipment_id = $2 AND a.status = 'active'
			  AND r.measured_at >= $3 AND r.measured_at < $4
			  AND r.measured_at <@ a.valid_during
			ORDER BY r.measured_at, r.device_id, r.seq
			LIMIT $5`, p.OrgID, p.ShipmentID, p.From, p.To, p.MaxRows)
	} else {
		view, ok := rollupViews[p.Bucket]
		if !ok {
			return nil, fmt.Errorf("shipment readings: no rollup for %s buckets", p.Bucket)
		}
		// periods: each active assignment clipped to the window [lo, hi),
		// with [fs, fe) the whole buckets inside it (fs > fe when there are
		// none). Assignment periods are half-open [from, to).
		rows, err = s.pool.Query(ctx, `WITH w AS (
				SELECT make_interval(secs => $5) AS width, TIMESTAMPTZ '2000-01-01 00:00:00+00' AS origin
			), clipped AS (
				SELECT a.device_id, a.valid_during,
					greatest($3::timestamptz, lower(a.valid_during)) AS lo,
					least($4::timestamptz, coalesce(upper(a.valid_during), $4::timestamptz)) AS hi
				FROM device_assignments a
				WHERE a.org_id = $1 AND a.shipment_id = $2 AND a.status = 'active'
				  AND a.valid_during && tstzrange($3, $4, '[)')
			), periods AS (
				SELECT c.*,
					CASE WHEN date_bin(w.width, c.lo, w.origin) = c.lo THEN c.lo
					     ELSE date_bin(w.width, c.lo, w.origin) + w.width END AS fs,
					date_bin(w.width, c.hi, w.origin) AS fe
				FROM clipped c CROSS JOIN w
				WHERE c.lo < c.hi
			), parts AS (
				SELECT v.device_id, v.bucket, v.min_milli, v.max_milli, v.sum_milli::bigint AS sum_milli,
					v.n::bigint AS n, v.door_open_n::bigint AS door_open_n
				FROM periods p
				JOIN LATERAL (
					SELECT * FROM `+view+` v
					WHERE v.org_id = $1 AND v.device_id = p.device_id AND v.bucket >= p.fs AND v.bucket < p.fe
				) v ON true
				UNION ALL
				SELECT r.device_id, date_bin(w.width, r.measured_at, w.origin) AS bucket,
					min(r.temp_c_milli), max(r.temp_c_milli), sum(r.temp_c_milli)::bigint,
					count(*)::bigint, (count(*) FILTER (WHERE r.door_open))::bigint
				FROM periods p
				CROSS JOIN LATERAL (VALUES (p.lo, least(p.fs, p.hi)), (greatest(p.fs, p.fe), p.hi)) e(s, t)
				JOIN readings r ON r.org_id = $1 AND r.device_id = p.device_id
					AND r.measured_at >= e.s AND r.measured_at < e.t
				CROSS JOIN w
				WHERE e.s < e.t AND r.measured_at <@ p.valid_during
				GROUP BY r.device_id, 2
			)
			SELECT device_id, bucket, min(min_milli), max(max_milli),
				round(sum(sum_milli)::numeric / sum(n))::integer, sum(n)::integer, sum(door_open_n)::integer
			FROM parts
			GROUP BY device_id, bucket
			ORDER BY bucket, device_id
			LIMIT $6`, p.OrgID, p.ShipmentID, p.From, p.To, p.Bucket.Seconds(), p.MaxRows)
	}
	if err != nil {
		return nil, fmt.Errorf("shipment readings: %w", err)
	}
	defer rows.Close()
	out := []shipments.ReadingPoint{}
	for rows.Next() {
		var pt shipments.ReadingPoint
		if err := rows.Scan(&pt.DeviceID, &pt.At, &pt.MinMilli, &pt.MaxMilli, &pt.AvgMilli, &pt.N, &pt.DoorOpen); err != nil {
			return nil, fmt.Errorf("scan reading: %w", err)
		}
		pt.At = pt.At.UTC()
		out = append(out, pt)
	}
	return out, rows.Err()
}
