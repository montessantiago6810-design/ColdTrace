package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/cases"
)

// CaseStore implements cases.Store on PostgreSQL (migration 00009).
type CaseStore struct {
	pool *pgxpool.Pool
}

// NewCaseStore returns a store backed by pool.
func NewCaseStore(pool *pgxpool.Pool) *CaseStore {
	return &CaseStore{pool: pool}
}

var _ cases.Store = (*CaseStore)(nil)

const caseColumns = `c.id, c.org_id, c.number, c.shipment_id, s.reference, c.alert_id, c.title, coalesce(c.note, ''),
	c.snapshot_format, c.snapshot_sha256, octet_length(c.snapshot), c.readings, c.created_by, u.display_name, c.created_at`

const caseFrom = ` FROM cases c
	JOIN shipments s ON s.org_id = c.org_id AND s.id = c.shipment_id
	JOIN users u ON u.id = c.created_by`

func scanCase(row pgx.Row, extra ...any) (cases.Case, error) {
	var c cases.Case
	dst := append([]any{&c.ID, &c.OrgID, &c.Number, &c.ShipmentID, &c.ShipmentReference, &c.AlertID, &c.Title, &c.Note,
		&c.SnapshotFormat, &c.SnapshotSHA256, &c.SnapshotBytes, &c.Readings, &c.CreatedBy, &c.CreatedByName, &c.CreatedAt}, extra...)
	err := row.Scan(dst...)
	c.CreatedAt = c.CreatedAt.UTC()
	return c, err
}

// List implements cases.Store.
func (s *CaseStore) List(ctx context.Context, f cases.ListFilter) ([]cases.Case, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+caseColumns+caseFrom+`
		WHERE c.org_id = $1 AND ($2::uuid IS NULL OR c.shipment_id = $2)
		ORDER BY c.created_at DESC, c.id DESC LIMIT $3`, f.OrgID, f.ShipmentID, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list cases: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (cases.Case, error) { return scanCase(row) })
	if err != nil {
		return nil, fmt.Errorf("list cases: %w", err)
	}
	return out, nil
}

// Get implements cases.Store.
func (s *CaseStore) Get(ctx context.Context, orgID, id uuid.UUID) (cases.Stored, error) {
	var st cases.Stored
	c, err := scanCase(s.pool.QueryRow(ctx, `SELECT `+caseColumns+`, c.snapshot`+caseFrom+` WHERE c.org_id = $1 AND c.id = $2`,
		orgID, id), &st.Snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		return cases.Stored{}, cases.ErrNotFound
	}
	if err != nil {
		return cases.Stored{}, fmt.Errorf("get case: %w", err)
	}
	st.Case = c
	return st, nil
}

// Create implements cases.Store. The evidence is read in one repeatable-
// read transaction, so readings, evaluations and alerts in the snapshot
// belong to the same moment. Two cases opened at once can pick the same
// number; the loser retries with a fresh snapshot.
func (s *CaseStore) Create(ctx context.Context, p cases.CreateParams) (cases.Stored, error) {
	var lastErr error
	for range 5 {
		st, err := s.create(ctx, p)
		if err == nil {
			return st, nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "40001" || (pgErr.Code == "23505" && pgErr.ConstraintName == "cases_org_number_key")) {
			lastErr = err
			continue
		}
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "cases_alert_key" && p.AlertID != nil {
			return cases.Stored{}, s.existing(ctx, p.OrgID, *p.AlertID)
		}
		return cases.Stored{}, err
	}
	return cases.Stored{}, fmt.Errorf("create case: %w", lastErr)
}

type caseOpened struct {
	CaseID         uuid.UUID  `json:"caseId"`
	Reference      string     `json:"reference"`
	ShipmentID     uuid.UUID  `json:"shipmentId"`
	AlertID        *uuid.UUID `json:"alertId"`
	SnapshotFormat string     `json:"snapshotFormat"`
	SnapshotSHA256 string     `json:"snapshotSha256"`
}

func (s *CaseStore) existing(ctx context.Context, orgID, alertID uuid.UUID) error {
	var id uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT id FROM cases WHERE org_id = $1 AND alert_id = $2`, orgID, alertID).Scan(&id); err != nil {
		return fmt.Errorf("find existing case: %w", err)
	}
	return &cases.ExistsError{CaseID: id}
}

func (s *CaseStore) create(ctx context.Context, p cases.CreateParams) (cases.Stored, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return cases.Stored{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	snap, err := collectEvidence(ctx, tx, p)
	if err != nil {
		return cases.Stored{}, err
	}
	var number int32
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(number), 0) + 1 FROM cases WHERE org_id = $1`, p.OrgID).Scan(&number); err != nil {
		return cases.Stored{}, fmt.Errorf("next case number: %w", err)
	}
	snap.Reference = cases.Reference(number)
	raw, digest, err := cases.EncodeSnapshot(snap)
	if err != nil {
		return cases.Stored{}, err
	}
	var note *string
	if p.Note != "" {
		note = &p.Note
	}
	if _, err := tx.Exec(ctx, `INSERT INTO cases (id, org_id, number, shipment_id, alert_id, title, note,
			snapshot_format, snapshot, snapshot_sha256, readings, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		p.ID, p.OrgID, number, p.ShipmentID, p.AlertID, p.Title, note,
		cases.SnapshotFormat, raw, digest, snap.ReadingCount(), p.By, p.At); err != nil {
		return cases.Stored{}, fmt.Errorf("insert case: %w", err)
	}
	// The outbox copy of the hash lets a relay send it outside the
	// database, so a later rewrite of row and hash together can be caught.
	if err := insertOutbox(ctx, tx, p.OrgID, "case.opened", "case", p.ID, caseOpened{
		CaseID: p.ID, Reference: snap.Reference, ShipmentID: p.ShipmentID, AlertID: p.AlertID,
		SnapshotFormat: cases.SnapshotFormat, SnapshotSHA256: digest,
	}, p.At); err != nil {
		return cases.Stored{}, err
	}
	st := cases.Stored{Snapshot: raw}
	st.Case, err = scanCase(tx.QueryRow(ctx, `SELECT `+caseColumns+caseFrom+` WHERE c.org_id = $1 AND c.id = $2`, p.OrgID, p.ID))
	if err != nil {
		return cases.Stored{}, fmt.Errorf("read case: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return cases.Stored{}, fmt.Errorf("commit case: %w", err)
	}
	return st, nil
}

// collectEvidence reads everything the snapshot holds. Readings count
// when they were received by p.At, so the snapshot shows what the
// dashboard could have shown at that time.
func collectEvidence(ctx context.Context, tx pgx.Tx, p cases.CreateParams) (cases.Snapshot, error) {
	snap := cases.Snapshot{
		Format: cases.SnapshotFormat, CaseID: p.ID, OrgID: p.OrgID, AlertID: p.AlertID, Title: p.Title,
		CapturedAt: p.At, CapturedBy: p.By,
	}
	sh, pr := &snap.Shipment, &snap.Profile
	err := tx.QueryRow(ctx, `SELECT s.id, s.reference, s.status, s.planned_start, s.planned_end, s.actual_start, s.actual_end,
			s.closed_at, s.version, p.id, p.code, p.name, v.version, v.min_c_milli, v.max_c_milli, v.max_excursion_min,
			v.max_cumulative_min, v.mkt_limit_c_milli, v.activation_energy_j_per_mol
		FROM shipments s
		JOIN product_profiles p ON p.org_id = s.org_id AND p.id = s.profile_id
		JOIN product_profile_versions v ON v.org_id = s.org_id AND v.profile_id = s.profile_id AND v.version = s.profile_version
		WHERE s.org_id = $1 AND s.id = $2`, p.OrgID, p.ShipmentID).Scan(
		&sh.ID, &sh.Reference, &sh.Status, &sh.PlannedStart, &sh.PlannedEnd, &sh.ActualStart, &sh.ActualEnd,
		&sh.ClosedAt, &sh.Version, &pr.ID, &pr.Code, &pr.Name, &pr.Version, &pr.MinCMilli, &pr.MaxCMilli, &pr.MaxExcursionMin,
		&pr.MaxCumulativeMin, &pr.MKTLimitCMilli, &pr.ActivationEnergyJPerMol)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, cases.ErrShipmentNotFound
	}
	if err != nil {
		return snap, fmt.Errorf("load shipment: %w", err)
	}

	if p.AlertID != nil {
		var existing *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT (SELECT c.id FROM cases c WHERE c.alert_id = a.id)
			FROM alerts a WHERE a.org_id = $1 AND a.shipment_id = $2 AND a.id = $3`, p.OrgID, p.ShipmentID, *p.AlertID).Scan(&existing)
		if errors.Is(err, pgx.ErrNoRows) {
			return snap, cases.ErrAlertNotFound
		}
		if err != nil {
			return snap, fmt.Errorf("load alert: %w", err)
		}
		if existing != nil {
			return snap, &cases.ExistsError{CaseID: *existing}
		}
	}

	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM device_assignments da
		JOIN readings r ON r.org_id = da.org_id AND r.device_id = da.device_id AND r.measured_at <@ da.valid_during
		WHERE da.org_id = $1 AND da.shipment_id = $2 AND da.status = 'active' AND r.received_at <= $3`,
		p.OrgID, p.ShipmentID, p.At).Scan(&n); err != nil {
		return snap, fmt.Errorf("count readings: %w", err)
	}
	if n > cases.MaxSnapshotReadings {
		return snap, cases.ErrTooManyReadings
	}

	if err := collectCaseAssignments(ctx, tx, p, &snap); err != nil {
		return snap, err
	}
	if err := collectReadings(ctx, tx, p, &snap); err != nil {
		return snap, err
	}
	return snap, collectAlerts(ctx, tx, p, &snap)
}

func collectCaseAssignments(ctx context.Context, tx pgx.Tx, p cases.CreateParams, snap *cases.Snapshot) error {
	rows, err := tx.Query(ctx, `SELECT da.id, da.device_id, d.serial, d.display_name, lower(da.valid_during), upper(da.valid_during),
			re.id, re.gap_threshold_min, re.evaluation
		FROM device_assignments da
		JOIN devices d ON d.org_id = da.org_id AND d.id = da.device_id
		LEFT JOIN evaluation_states es ON es.assignment_id = da.id
		LEFT JOIN rule_evaluations re ON re.id = es.last_evaluation_id
		WHERE da.org_id = $1 AND da.shipment_id = $2 AND da.status = 'active'
		ORDER BY lower(da.valid_during), da.id`, p.OrgID, p.ShipmentID)
	if err != nil {
		return fmt.Errorf("load assignments: %w", err)
	}
	snap.Assignments, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (cases.SnapshotAssignment, error) {
		var a cases.SnapshotAssignment
		var evalID *int64
		var gapMin *int32
		var evalJSON []byte
		if err := row.Scan(&a.ID, &a.DeviceID, &a.DeviceSerial, &a.DeviceName, &a.From, &a.To, &evalID, &gapMin, &evalJSON); err != nil {
			return a, err
		}
		a.Readings = []cases.SnapshotReading{}
		if evalID != nil && gapMin != nil {
			ev := &cases.SnapshotEvaluation{ID: *evalID, GapThresholdMin: *gapMin}
			if err := json.Unmarshal(evalJSON, &ev.Result); err != nil {
				return a, fmt.Errorf("decode evaluation %d: %w", *evalID, err)
			}
			a.Evaluation = ev
		}
		return a, nil
	})
	if err != nil {
		return fmt.Errorf("load assignments: %w", err)
	}
	return nil
}

func collectReadings(ctx context.Context, tx pgx.Tx, p cases.CreateParams, snap *cases.Snapshot) error {
	index := make(map[uuid.UUID]int, len(snap.Assignments))
	for i, a := range snap.Assignments {
		index[a.ID] = i
	}
	rows, err := tx.Query(ctx, `SELECT da.id, r.measured_at, r.seq, r.temp_c_milli, r.door_open
		FROM device_assignments da
		JOIN readings r ON r.org_id = da.org_id AND r.device_id = da.device_id AND r.measured_at <@ da.valid_during
		WHERE da.org_id = $1 AND da.shipment_id = $2 AND da.status = 'active' AND r.received_at <= $3
		ORDER BY da.id, r.measured_at, r.seq`, p.OrgID, p.ShipmentID, p.At)
	if err != nil {
		return fmt.Errorf("load readings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var r cases.SnapshotReading
		if err := rows.Scan(&id, &r.MeasuredAt, &r.Seq, &r.TempCMilli, &r.DoorOpen); err != nil {
			return fmt.Errorf("scan reading: %w", err)
		}
		i, ok := index[id]
		if !ok {
			return fmt.Errorf("load readings: unknown assignment %s", id)
		}
		snap.Assignments[i].Readings = append(snap.Assignments[i].Readings, r)
	}
	return rows.Err()
}

func collectAlerts(ctx context.Context, tx pgx.Tx, p cases.CreateParams, snap *cases.Snapshot) error {
	rows, err := tx.Query(ctx, `SELECT id, assignment_id, rule_id, rule, coalesce(direction, ''), episode_start, episode_end,
			limit_ms, observed_ms, mkt_c_milli, status, escalation_level, opened_at
		FROM alerts WHERE org_id = $1 AND shipment_id = $2
		ORDER BY opened_at, id`, p.OrgID, p.ShipmentID)
	if err != nil {
		return fmt.Errorf("load alerts: %w", err)
	}
	snap.Alerts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (cases.SnapshotAlert, error) {
		var a cases.SnapshotAlert
		err := row.Scan(&a.ID, &a.AssignmentID, &a.RuleID, &a.Rule, &a.Direction, &a.EpisodeStart, &a.EpisodeEnd,
			&a.LimitMs, &a.ObservedMs, &a.MKTCMilli, &a.Status, &a.EscalationLevel, &a.OpenedAt)
		return a, err
	})
	if err != nil {
		return fmt.Errorf("load alerts: %w", err)
	}
	return nil
}
