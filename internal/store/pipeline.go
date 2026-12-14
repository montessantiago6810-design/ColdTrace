package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/pipeline"
)

// PipelineStore reads the pipeline health figures of one organization.
type PipelineStore struct {
	pool *pgxpool.Pool
}

// NewPipelineStore returns a store backed by pool.
func NewPipelineStore(pool *pgxpool.Pool) *PipelineStore { return &PipelineStore{pool: pool} }

// watchedDevices are the active sensors assigned, at $2, to a shipment of
// organization $1 that is in transit.
const watchedDevices = `
SELECT da.device_id, d.serial, s.id AS shipment_id, s.reference
FROM device_assignments da
JOIN shipments s ON s.org_id = da.org_id AND s.id = da.shipment_id AND s.status = 'in_transit'
JOIN devices d ON d.org_id = da.org_id AND d.id = da.device_id AND d.status = 'active'
WHERE da.org_id = $1 AND da.status = 'active' AND da.valid_during @> $2::timestamptz`

// Health reads every figure in one repeatable-read snapshot.
func (s *PipelineStore) Health(ctx context.Context, orgID uuid.UUID, now time.Time, p pipeline.Policy) (pipeline.Health, error) {
	h := pipeline.Health{GeneratedAt: now}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := s.ingest(ctx, tx, orgID, now, p, &h.Ingest); err != nil {
			return err
		}
		if err := s.devices(ctx, tx, orgID, now, p, &h.Devices); err != nil {
			return err
		}
		if err := s.evaluator(ctx, tx, orgID, now, &h.Evaluator); err != nil {
			return err
		}
		return s.jobs(ctx, tx, orgID, &h.Jobs, &h.Outbox)
	})
	if err != nil {
		return pipeline.Health{}, fmt.Errorf("pipeline health: %w", err)
	}
	return h, nil
}

func (s *PipelineStore) ingest(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, now time.Time, p pipeline.Policy, in *pipeline.Ingest) error {
	var p50, p95 *float64
	err := tx.QueryRow(ctx, `WITH w AS (`+watchedDevices+`)
		SELECT
			(SELECT max(r.received_at) FROM readings r JOIN w ON r.device_id = w.device_id
				WHERE r.org_id = $1 AND r.measured_at > $2::timestamptz - interval '1 day' AND r.measured_at <= $2 AND r.received_at <= $2),
			count(*),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM r.received_at - r.measured_at)),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM r.received_at - r.measured_at))
		FROM readings r JOIN w ON r.device_id = w.device_id
		WHERE r.org_id = $1 AND r.source = 'mqtt' AND r.measured_at > $2::timestamptz - make_interval(secs => $3)
			AND r.measured_at <= $2 AND r.received_at <= $2`,
		orgID, now, p.LiveWindow.Seconds()).Scan(&in.LastReceivedAt, &in.LiveReadings, &p50, &p95)
	if err != nil {
		return fmt.Errorf("live readings: %w", err)
	}
	in.LastReceivedAt = utcPtr(in.LastReceivedAt)
	in.LagP50, in.LagP95 = seconds(p50), seconds(p95)
	rows, err := tx.Query(ctx, `SELECT hour, received, inserted, duplicates, dropped FROM ingest_counters
		WHERE org_id = $1 AND hour > $2::timestamptz - interval '24 hours' AND hour <= $2 ORDER BY hour`, orgID, now)
	if err != nil {
		return fmt.Errorf("ingest counters: %w", err)
	}
	in.Hours, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pipeline.HourCounts, error) {
		var c pipeline.HourCounts
		err := row.Scan(&c.Hour, &c.Received, &c.Inserted, &c.Duplicates, &c.Dropped)
		c.Hour = c.Hour.UTC()
		return c, err
	})
	if err != nil {
		return fmt.Errorf("ingest counters: %w", err)
	}
	return nil
}

func seconds(v *float64) *time.Duration {
	if v == nil {
		return nil
	}
	d := time.Duration(max(0, *v) * float64(time.Second)).Round(time.Millisecond)
	return &d
}

func (s *PipelineStore) devices(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, now time.Time, p pipeline.Policy, d *pipeline.Devices) error {
	rows, err := tx.Query(ctx, `WITH w AS (`+watchedDevices+`),
		last AS (
			SELECT w.*, lr.measured_at AS last_at FROM w
			LEFT JOIN LATERAL (
				SELECT r.measured_at FROM readings r
				WHERE r.org_id = $1 AND r.device_id = w.device_id AND r.measured_at <= $2 AND r.received_at <= $2
				ORDER BY r.measured_at DESC LIMIT 1
			) lr ON true
		)
		SELECT device_id, serial, shipment_id, reference, last_at,
			count(*) OVER (), count(*) FILTER (WHERE last_at IS NULL OR last_at < $2::timestamptz - make_interval(secs => $3)) OVER ()
		FROM last
		ORDER BY (last_at IS NULL OR last_at < $2::timestamptz - make_interval(secs => $3)) DESC, last_at NULLS FIRST, serial, shipment_id`,
		orgID, now, p.StaleAfter.Seconds())
	if err != nil {
		return fmt.Errorf("watched devices: %w", err)
	}
	defer rows.Close()
	cutoff := now.Add(-p.StaleAfter)
	for rows.Next() {
		var sd pipeline.StaleDevice
		var watched, stale int
		if err := rows.Scan(&sd.DeviceID, &sd.Serial, &sd.ShipmentID, &sd.ShipmentReference, &sd.LastReadingAt, &watched, &stale); err != nil {
			return fmt.Errorf("watched devices: %w", err)
		}
		d.Watched, d.StaleCount = watched, stale
		sd.LastReadingAt = utcPtr(sd.LastReadingAt)
		if (sd.LastReadingAt == nil || sd.LastReadingAt.Before(cutoff)) && len(d.Stale) < pipeline.MaxStaleListed {
			d.Stale = append(d.Stale, sd)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("watched devices: %w", err)
	}
	return nil
}

func (s *PipelineStore) evaluator(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, now time.Time, e *pipeline.Evaluator) error {
	var maxLag *float64
	var oldest *time.Time
	err := tx.QueryRow(ctx, `SELECT count(*),
			count(*) FILTER (WHERE es.checked_at IS NULL),
			min(es.checked_at),
			max(extract(epoch FROM $2::timestamptz - coalesce(es.watermark, lower(da.valid_during))))
		FROM device_assignments da
		JOIN shipments s ON s.org_id = da.org_id AND s.id = da.shipment_id AND s.status IN ('in_transit', 'delivered')
		LEFT JOIN evaluation_states es ON es.assignment_id = da.id
		WHERE da.org_id = $1 AND da.status = 'active' AND lower(da.valid_during) <= $2 AND es.final_at IS NULL`,
		orgID, now).Scan(&e.Live, &e.NeverChecked, &oldest, &maxLag)
	if err != nil {
		return fmt.Errorf("evaluator: %w", err)
	}
	e.OldestCheckAt = utcPtr(oldest)
	if maxLag != nil {
		d := time.Duration(max(0, *maxLag) * float64(time.Second)).Round(time.Second)
		e.MaxWatermarkLag = &d
	}
	return nil
}

func (s *PipelineStore) jobs(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, j *pipeline.Jobs, o *pipeline.Outbox) error {
	err := tx.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE status = 'queued'),
			count(*) FILTER (WHERE status = 'queued' AND attempts > 0),
			count(*) FILTER (WHERE status = 'running'),
			count(*) FILTER (WHERE status = 'dead'),
			min(run_after) FILTER (WHERE status = 'queued')
		FROM jobs WHERE org_id = $1`, orgID).Scan(&j.Queued, &j.Retrying, &j.Running, &j.Dead, &j.OldestDueAt)
	if err != nil {
		return fmt.Errorf("job counts: %w", err)
	}
	j.OldestDueAt = utcPtr(j.OldestDueAt)
	rows, err := tx.Query(ctx, `SELECT id, kind, attempts, last_error, created_at, finished_at, coalesce(payload->>'type', '')
		FROM jobs WHERE org_id = $1 AND status = 'dead' ORDER BY finished_at DESC, id DESC LIMIT $2`, orgID, pipeline.MaxDeadListed)
	if err != nil {
		return fmt.Errorf("dead jobs: %w", err)
	}
	j.RecentDead, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pipeline.DeadJob, error) {
		var d pipeline.DeadJob
		err := row.Scan(&d.ID, &d.Kind, &d.Attempts, &d.LastError, &d.CreatedAt, &d.FinishedAt, &d.Event)
		d.CreatedAt, d.FinishedAt = d.CreatedAt.UTC(), d.FinishedAt.UTC()
		return d, err
	})
	if err != nil {
		return fmt.Errorf("dead jobs: %w", err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*), min(created_at) FROM outbox_events WHERE org_id = $1 AND published_at IS NULL`,
		orgID).Scan(&o.Pending, &o.OldestAt); err != nil {
		return fmt.Errorf("outbox: %w", err)
	}
	o.OldestAt = utcPtr(o.OldestAt)
	return nil
}

// Requeue implements api.PipelineSource through JobStore.Requeue.
func (s *PipelineStore) Requeue(ctx context.Context, orgID uuid.UUID, id int64, extra int, now time.Time) error {
	return NewJobStore(s.pool).Requeue(ctx, orgID, id, extra, now)
}
