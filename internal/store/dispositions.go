package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

var _ cases.DispositionStore = (*CaseStore)(nil)

const dispositionColumns = `d.id, d.org_id, d.case_id, d.decision, d.rationale, d.snapshot_sha256, d.reauthenticated_at,
	d.decided_by, u.display_name, d.decided_at, d.record_sha256`

func scanDisposition(row pgx.Row) (cases.Disposition, error) {
	var d cases.Disposition
	var decision string
	err := row.Scan(&d.ID, &d.OrgID, &d.CaseID, &decision, &d.Rationale, &d.SnapshotSHA256, &d.ReauthenticatedAt,
		&d.DecidedBy, &d.DecidedByName, &d.DecidedAt, &d.RecordSHA256)
	d.Decision = cases.Decision(decision)
	d.ReauthenticatedAt, d.DecidedAt = d.ReauthenticatedAt.UTC(), d.DecidedAt.UTC()
	return d, err
}

// InsertDisposition implements cases.DispositionStore (migration 00012).
// The unique case_id makes concurrent decisions on one case end with one
// row; the composite foreign key makes the snapshot hash the case's own.
func (s *CaseStore) InsertDisposition(ctx context.Context, d cases.Disposition) (cases.Disposition, error) {
	_, err := s.pool.Exec(ctx, `INSERT INTO case_dispositions (id, org_id, case_id, decision, rationale, snapshot_sha256,
		reauthenticated_at, decided_by, decided_at, record_sha256) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		d.ID, d.OrgID, d.CaseID, string(d.Decision), d.Rationale, d.SnapshotSHA256, d.ReauthenticatedAt, d.DecidedBy,
		d.DecidedAt, d.RecordSHA256)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "case_dispositions_case_key" {
		return cases.Disposition{}, cases.ErrDispositionExists
	}
	if err != nil {
		return cases.Disposition{}, fmt.Errorf("insert disposition: %w", err)
	}
	return s.Disposition(ctx, d.OrgID, d.CaseID)
}

// Disposition implements cases.DispositionStore.
func (s *CaseStore) Disposition(ctx context.Context, orgID, caseID uuid.UUID) (cases.Disposition, error) {
	d, err := scanDisposition(s.pool.QueryRow(ctx, `SELECT `+dispositionColumns+` FROM case_dispositions d
		JOIN users u ON u.id = d.decided_by WHERE d.org_id = $1 AND d.case_id = $2`, orgID, caseID))
	if errors.Is(err, pgx.ErrNoRows) {
		return cases.Disposition{}, cases.ErrNoDisposition
	}
	if err != nil {
		return cases.Disposition{}, fmt.Errorf("get disposition: %w", err)
	}
	return d, nil
}
