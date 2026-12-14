package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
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
// batch). It adds the batch to the ingest counters of each organization
// and UTC hour of receipt (in key order, so concurrent writers lock the
// counter rows in the same order) and reports the readings that matched a
// device and those inserted.
const insertFromStaging = `
WITH staged AS (
    SELECT s.*, date_trunc('hour', s.received_at, 'UTC') AS hour FROM readings_staging s
), known AS (
    SELECT s.*
    FROM staged s
    JOIN devices d ON d.id = s.device_id AND d.org_id = s.org_id AND d.status = 'active'
), inserted AS (
    INSERT INTO readings (org_id, device_id, seq, measured_at, received_at, temp_c_milli, door_open, battery_pct, source)
    SELECT org_id, device_id, seq, measured_at, received_at, temp_c_milli, door_open, battery_pct, source
    FROM known
    ORDER BY device_id, measured_at, seq
    ON CONFLICT (device_id, seq, measured_at) DO NOTHING
    RETURNING org_id, date_trunc('hour', received_at, 'UTC') AS hour
), tally AS (
    SELECT st.org_id, st.hour, st.n AS received,
        coalesce((SELECT count(*) FROM known k WHERE k.org_id = st.org_id AND k.hour = st.hour), 0) AS matched,
        coalesce((SELECT count(*) FROM inserted i WHERE i.org_id = st.org_id AND i.hour = st.hour), 0) AS stored
    FROM (SELECT org_id, hour, count(*) AS n FROM staged GROUP BY org_id, hour) st
    JOIN organizations o ON o.id = st.org_id
), counted AS (
    INSERT INTO ingest_counters AS c (org_id, hour, received, inserted, duplicates, dropped)
    SELECT org_id, hour, received, stored, matched - stored, received - matched
    FROM tally ORDER BY org_id, hour
    ON CONFLICT (org_id, hour) DO UPDATE SET
        received = c.received + EXCLUDED.received, inserted = c.inserted + EXCLUDED.inserted,
        duplicates = c.duplicates + EXCLUDED.duplicates, dropped = c.dropped + EXCLUDED.dropped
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

// BackfillStore adds the lookups of the gateway backfill endpoint.
type BackfillStore struct {
	*ReadingStore
	q *db.Queries
}

// NewBackfillStore wraps pool.
func NewBackfillStore(pool *pgxpool.Pool) *BackfillStore {
	return &BackfillStore{ReadingStore: NewReadingStore(pool), q: db.New(pool)}
}

var _ ingest.BackfillStore = (*BackfillStore)(nil)

// Gateway implements ingest.BackfillStore.
func (s *BackfillStore) Gateway(ctx context.Context, id uuid.UUID) (ingest.Gateway, bool, error) {
	row, err := s.q.GetDeviceCredential(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ingest.Gateway{}, false, nil
	}
	if err != nil {
		return ingest.Gateway{}, false, fmt.Errorf("get device credential: %w", err)
	}
	gw := ingest.Gateway{
		ID: row.ID, OrgID: row.OrgID,
		Active:    row.Status == string(devices.StatusActive),
		IsGateway: row.Kind == string(devices.KindGateway),
	}
	if len(row.CredentialHash) != len(gw.Key) {
		return ingest.Gateway{}, false, fmt.Errorf("device %s: credential hash has %d bytes", id, len(row.CredentialHash))
	}
	copy(gw.Key[:], row.CredentialHash)
	return gw, true, nil
}

// ActiveDevices implements ingest.BackfillStore.
func (s *BackfillStore) ActiveDevices(ctx context.Context, orgID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	rows, err := s.q.ActiveDeviceIDs(ctx, db.ActiveDeviceIDsParams{OrgID: orgID, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("active devices: %w", err)
	}
	out := make(map[uuid.UUID]bool, len(rows))
	for _, id := range rows {
		out[id] = true
	}
	return out, nil
}
