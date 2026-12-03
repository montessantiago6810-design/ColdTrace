package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
)

// ReadingStore writes readings in batches.
type ReadingStore struct {
	pool *pgxpool.Pool
}

// NewReadingStore wraps pool.
func NewReadingStore(pool *pgxpool.Pool) *ReadingStore { return &ReadingStore{pool: pool} }

var _ ingest.Sink = (*ReadingStore)(nil)

var stagingColumns = []string{
	"org_id", "device_id", "seq", "measured_at", "received_at", "temp_c_milli", "door_open", "battery_pct", "source",
}

// insertFromStaging keeps only readings of active devices of the stated
// organization and skips keys that already exist (or repeat within the
// batch). It reports the readings that matched a device and those inserted.
const insertFromStaging = `
WITH known AS (
    SELECT s.*
    FROM readings_staging s
    JOIN devices d ON d.id = s.device_id AND d.org_id = s.org_id AND d.status = 'active'
), inserted AS (
    INSERT INTO readings (org_id, device_id, seq, measured_at, received_at, temp_c_milli, door_open, battery_pct, source)
    SELECT org_id, device_id, seq, measured_at, received_at, temp_c_milli, door_open, battery_pct, source
    FROM known
    ORDER BY device_id, measured_at, seq
    ON CONFLICT (device_id, seq, measured_at) DO NOTHING
    RETURNING 1
)
SELECT (SELECT count(*) FROM known), (SELECT count(*) FROM inserted)`

// WriteBatch implements ingest.Sink: COPY into a transaction-local staging
// table, then one INSERT … SELECT … ON CONFLICT DO NOTHING. Either the whole
// batch is stored or nothing is.
func (s *ReadingStore) WriteBatch(ctx context.Context, readings []ingest.Reading) (ingest.WriteResult, error) {
	if len(readings) == 0 {
		return ingest.WriteResult{}, nil
	}
	var known, inserted int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
CREATE TEMP TABLE readings_staging (
    org_id uuid, device_id uuid, seq bigint, measured_at timestamptz, received_at timestamptz,
    temp_c_milli integer, door_open boolean, battery_pct smallint, source text
) ON COMMIT DROP`); err != nil {
			return fmt.Errorf("create staging table: %w", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"readings_staging"}, stagingColumns, pgx.CopyFromSlice(len(readings), func(i int) ([]any, error) {
			r := readings[i]
			return []any{r.OrgID, r.DeviceID, r.Seq, r.MeasuredAt, r.ReceivedAt, r.TempCMilli, r.DoorOpen, r.BatteryPct, string(r.Source)}, nil
		})); err != nil {
			return fmt.Errorf("copy readings: %w", err)
		}
		if err := tx.QueryRow(ctx, insertFromStaging).Scan(&known, &inserted); err != nil {
			return fmt.Errorf("insert readings: %w", err)
		}
		return nil
	})
	if err != nil {
		return ingest.WriteResult{}, err
	}
	return ingest.WriteResult{
		Inserted:      int(inserted),
		Duplicates:    int(known - inserted),
		UnknownDevice: len(readings) - int(known),
	}, nil
}
