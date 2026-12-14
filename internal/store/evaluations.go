package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/evaluator"
	"github.com/montessantiago6810-design/coldtrace/internal/ingest"
	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

// EvaluationStore implements evaluator.Store on PostgreSQL (migration
// 00007). Queries use plain pgx: they lock rows and read tstzrange bounds.
type EvaluationStore struct {
	pool *pgxpool.Pool
}

// NewEvaluationStore returns a store backed by pool.
func NewEvaluationStore(pool *pgxpool.Pool) *EvaluationStore {
	return &EvaluationStore{pool: pool}
}

var _ evaluator.Store = (*EvaluationStore)(nil)

// Due implements evaluator.Store: started active assignments of shipments
// in transit or delivered, closed shipments still waiting for their final
// evaluation, and finished ones for as long as a backfill could still
// deliver readings of their period (post-close data).
func (s *EvaluationStore) Due(ctx context.Context, now time.Time, limit int) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id
		FROM device_assignments a
		JOIN shipments s ON s.org_id = a.org_id AND s.id = a.shipment_id
		LEFT JOIN evaluation_states e ON e.assignment_id = a.id
		WHERE a.status = 'active' AND lower(a.valid_during) < $1
		  AND (s.status IN ('in_transit', 'delivered')
		       OR (s.status = 'closed' AND (e.final_at IS NULL
		           OR coalesce(upper(a.valid_during), s.actual_end) > $1 - make_interval(secs => $3))))
		ORDER BY e.checked_at NULLS FIRST, a.id
		LIMIT $2`, now, limit, ingest.MaxBackfillAge.Seconds())
	if err != nil {
		return nil, fmt.Errorf("due assignments: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// evalState is an evaluation_states row with what the step needs from the
// assignment, shipment and pinned profile version.
type evalState struct {
	assignmentID, orgID, shipmentID, deviceID    uuid.UUID
	watermark, evaluatedThrough, receivedThrough *time.Time
	inputDigest, outcomeDigest                   []byte
	lastEvaluationID                             *int64
	windowReadings                               int
	finalAt                                      *time.Time
	postCloseReadings                            int

	period           evaluator.Period
	assignmentStatus string
	shipmentStatus   string
	closedAt         *time.Time
	profileID        uuid.UUID
	profileVersion   int32
	limits           rules.Limits
}

// Step implements evaluator.Store.
func (s *EvaluationStore) Step(ctx context.Context, assignmentID uuid.UUID, now time.Time, p evaluator.Policy) (evaluator.StepResult, error) {
	var res evaluator.StepResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		res = evaluator.StepResult{}
		if _, err := tx.Exec(ctx, `INSERT INTO evaluation_states (assignment_id, org_id, shipment_id, device_id)
			SELECT id, org_id, shipment_id, device_id FROM device_assignments WHERE id = $1 AND status = 'active'
			ON CONFLICT (assignment_id) DO NOTHING`, assignmentID); err != nil {
			return fmt.Errorf("create evaluation state: %w", err)
		}
		st, err := lockState(ctx, tx, assignmentID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // withdrawn before it started: nothing to evaluate
		}
		if err != nil {
			return err
		}
		st.period.From = st.period.From.UTC()
		st.period.To = utcPtr(st.period.To)

		switch {
		case st.assignmentStatus != "active":
		case st.finalAt != nil:
			if err := s.postClose(ctx, tx, st, now, &res); err != nil {
				return err
			}
		case st.shipmentStatus == "closed" && st.closedAt != nil:
			start, end, ok := evaluator.FinalWindow(st.period, *st.closedAt)
			if ok {
				if err := s.evaluate(ctx, tx, st, now, p, start, end, end, *st.closedAt, true, &res); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE evaluation_states SET final_at = $2 WHERE assignment_id = $1`, st.assignmentID, now); err != nil {
				return fmt.Errorf("finalize: %w", err)
			}
			res.Finalized = true
			st.finalAt = &now
			if err := s.postClose(ctx, tx, st, now, &res); err != nil {
				return err
			}
		case st.shipmentStatus == "in_transit" || st.shipmentStatus == "delivered":
			var newest *time.Time
			if err := tx.QueryRow(ctx, `SELECT max(measured_at) FROM readings
				WHERE org_id = $1 AND device_id = $2 AND measured_at >= $3 AND measured_at < coalesce($4::timestamptz, 'infinity'::timestamptz)
				  AND measured_at <= $5 AND received_at <= $5`,
				st.orgID, st.deviceID, st.period.From, st.period.To, now).Scan(&newest); err != nil {
				return fmt.Errorf("newest reading: %w", err)
			}
			wm := p.Watermark(now, utcPtr(newest), st.watermark)
			res.Watermark = &wm
			if start, end, ok := evaluator.Window(st.period, wm); ok {
				if err := s.evaluate(ctx, tx, st, now, p, start, end, wm, now, false, &res); err != nil {
					return err
				}
			} else if _, err := tx.Exec(ctx, `UPDATE evaluation_states SET watermark = $2 WHERE assignment_id = $1`, st.assignmentID, wm); err != nil {
				return fmt.Errorf("advance watermark: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE evaluation_states SET checked_at = $2 WHERE assignment_id = $1`, st.assignmentID, now); err != nil {
			return fmt.Errorf("mark checked: %w", err)
		}
		return nil
	})
	if err != nil {
		return evaluator.StepResult{}, fmt.Errorf("evaluate assignment %s: %w", assignmentID, err)
	}
	return res, nil
}

func lockState(ctx context.Context, tx pgx.Tx, assignmentID uuid.UUID) (evalState, error) {
	st := evalState{assignmentID: assignmentID}
	err := tx.QueryRow(ctx, `SELECT e.org_id, e.shipment_id, e.device_id, e.watermark, e.evaluated_through, e.received_through,
			e.input_sha256, e.outcome_sha256, e.last_evaluation_id, e.window_readings, e.final_at, e.post_close_readings,
			lower(a.valid_during), upper(a.valid_during), a.status, s.status, s.closed_at, s.profile_id, s.profile_version,
			v.min_c_milli, v.max_c_milli, v.max_excursion_min, v.max_cumulative_min, v.mkt_limit_c_milli, v.activation_energy_j_per_mol
		FROM evaluation_states e
		JOIN device_assignments a ON a.id = e.assignment_id
		JOIN shipments s ON s.org_id = e.org_id AND s.id = e.shipment_id
		JOIN product_profile_versions v ON v.org_id = s.org_id AND v.profile_id = s.profile_id AND v.version = s.profile_version
		WHERE e.assignment_id = $1
		FOR UPDATE OF e`, assignmentID).Scan(
		&st.orgID, &st.shipmentID, &st.deviceID, &st.watermark, &st.evaluatedThrough, &st.receivedThrough,
		&st.inputDigest, &st.outcomeDigest, &st.lastEvaluationID, &st.windowReadings, &st.finalAt, &st.postCloseReadings,
		&st.period.From, &st.period.To, &st.assignmentStatus, &st.shipmentStatus, &st.closedAt, &st.profileID, &st.profileVersion,
		&st.limits.MinCMilli, &st.limits.MaxCMilli, &st.limits.MaxExcursionMin, &st.limits.MaxCumulativeMin,
		&st.limits.MKTLimitCMilli, &st.limits.ActivationEnergyJPerMol)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return st, err
		}
		return st, fmt.Errorf("lock evaluation state: %w", err)
	}
	st.watermark, st.evaluatedThrough, st.receivedThrough = utcPtr(st.watermark), utcPtr(st.evaluatedThrough), utcPtr(st.receivedThrough)
	st.closedAt = utcPtr(st.closedAt)
	return st, nil
}

// evaluate runs the engine over [start, end) with the readings received up
// to receivedBy, records the evaluation when its outcome changed (or late
// data or the close made it necessary) and opens or widens alerts.
func (s *EvaluationStore) evaluate(ctx context.Context, tx pgx.Tx, st evalState, now time.Time, p evaluator.Policy,
	start, end, watermark, receivedBy time.Time, final bool, res *evaluator.StepResult,
) error {
	// Cheap probe first: same window, same readings → nothing to do.
	var n int
	var newestReceived *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*), max(received_at) FROM readings
		WHERE org_id = $1 AND device_id = $2 AND measured_at >= $3 AND measured_at < $4 AND received_at <= $5`,
		st.orgID, st.deviceID, start, end, receivedBy).Scan(&n, &newestReceived); err != nil {
		return fmt.Errorf("probe readings: %w", err)
	}
	newestReceived = utcPtr(newestReceived)
	if !final && st.lastEvaluationID != nil && n == st.windowReadings && sameTime(st.evaluatedThrough, &end) &&
		sameTime(st.receivedThrough, newestReceived) {
		_, err := tx.Exec(ctx, `UPDATE evaluation_states SET watermark = $2 WHERE assignment_id = $1`, st.assignmentID, watermark)
		return err
	}

	rows, err := tx.Query(ctx, `SELECT seq, measured_at, temp_c_milli, coalesce(door_open, false), received_at FROM readings
		WHERE org_id = $1 AND device_id = $2 AND measured_at >= $3 AND measured_at < $4 AND received_at <= $5
		ORDER BY measured_at, seq`, st.orgID, st.deviceID, start, end, receivedBy)
	if err != nil {
		return fmt.Errorf("load readings: %w", err)
	}
	readings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (evaluator.Reading, error) {
		var r evaluator.Reading
		err := row.Scan(&r.Seq, &r.MeasuredAt, &r.TempCMilli, &r.DoorOpen, &r.ReceivedAt)
		r.MeasuredAt, r.ReceivedAt = r.MeasuredAt.UTC(), r.ReceivedAt.UTC()
		return r, err
	})
	if err != nil {
		return fmt.Errorf("load readings: %w", err)
	}

	params := p.Params()
	input := evaluator.InputDigest(st.profileID.String(), st.profileVersion, st.limits, params, start, end, readings)
	engineIn := rules.Input{Limits: st.limits, Params: params, WindowStart: start, WindowEnd: end,
		Readings: make([]rules.Reading, len(readings))}
	for i, r := range readings {
		engineIn.Readings[i] = r.Reading
	}
	ev, err := rules.Evaluate(engineIn)
	if err != nil {
		return fmt.Errorf("rule engine: %w", err)
	}
	outcome := evaluator.OutcomeDigest(ev)
	late := evaluator.LateReadings(readings, st.evaluatedThrough, st.receivedThrough)
	evJSON, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode evaluation: %w", err)
	}

	sameInput := bytes.Equal(st.inputDigest, input[:])
	record := st.lastEvaluationID == nil || final || (!sameInput && (late > 0 || !bytes.Equal(st.outcomeDigest, outcome[:])))
	evaluationID := st.lastEvaluationID
	if record {
		trigger := evaluator.TriggerWatermark
		switch {
		case final:
			trigger = evaluator.TriggerFinal
		case late > 0:
			trigger = evaluator.TriggerLateData
		}
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO rule_evaluations (org_id, shipment_id, assignment_id, device_id, engine_version,
				profile_id, profile_version, gap_threshold_min, window_start, window_end, watermark, trigger, readings, late_readings,
				input_sha256, outcome_sha256, evaluation, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18) RETURNING id`,
			st.orgID, st.shipmentID, st.assignmentID, st.deviceID, ev.EngineVersion, st.profileID, st.profileVersion,
			int64(params.GapThreshold/time.Minute), start, end, watermark, string(trigger), ev.Readings, late,
			input[:], outcome[:], evJSON, now).Scan(&id); err != nil {
			return fmt.Errorf("record evaluation: %w", err)
		}
		evaluationID = &id
		res.Evaluated, res.Trigger, res.LateReadings = true, trigger, late
	}

	if err := s.applyAlerts(ctx, tx, st, ev, *evaluationID, now, res); err != nil {
		return err
	}

	recorded := 0
	if record {
		recorded = 1
	}
	if _, err := tx.Exec(ctx, `UPDATE evaluation_states SET watermark = $2, evaluated_through = $3, received_through = $4,
			input_sha256 = $5, outcome_sha256 = $6, last_evaluation_id = $7, current_evaluation = $8,
			evaluations = evaluations + $9, late_readings = late_readings + $10, window_readings = $11
		WHERE assignment_id = $1`,
		st.assignmentID, watermark, end, newestReceived, input[:], outcome[:], *evaluationID, evJSON, recorded, res.LateReadings, n); err != nil {
		return fmt.Errorf("update evaluation state: %w", err)
	}
	return nil
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// applyAlerts opens an alert for every candidate that matches none of the
// assignment's alerts and widens the ones that match.
func (s *EvaluationStore) applyAlerts(ctx context.Context, tx pgx.Tx, st evalState, ev rules.Evaluation, evaluationID int64,
	now time.Time, res *evaluator.StepResult,
) error {
	candidates := evaluator.Candidates(ev)
	if len(candidates) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id, rule_id, coalesce(direction, ''), episode_key, episode_start, episode_end
		FROM alerts WHERE assignment_id = $1 ORDER BY opened_at, id`, st.assignmentID)
	if err != nil {
		return fmt.Errorf("load alerts: %w", err)
	}
	existing, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (evaluator.Alert, error) {
		var a evaluator.Alert
		var id uuid.UUID
		var dir string
		err := row.Scan(&id, &a.RuleID, &dir, &a.Key, &a.Start, &a.End)
		a.ID, a.Direction, a.Start, a.End = id.String(), rules.Direction(dir), a.Start.UTC(), a.End.UTC()
		return a, err
	})
	if err != nil {
		return fmt.Errorf("load alerts: %w", err)
	}

	for _, c := range candidates {
		var direction *string
		if c.Direction != "" {
			d := string(c.Direction)
			direction = &d
		}
		if i := evaluator.Match(existing, c); i >= 0 {
			start, end := evaluator.Widen(existing[i], c)
			tag, err := tx.Exec(ctx, `UPDATE alerts SET episode_start = $2, episode_end = $3,
					observed_ms = CASE WHEN $4::bigint IS NULL THEN observed_ms ELSE greatest(observed_ms, $4) END,
					mkt_c_milli = coalesce($5::integer, mkt_c_milli), last_evaluation_id = greatest(last_evaluation_id, $6), updated_at = $7
				WHERE id = $1 AND (episode_start <> $2 OR episode_end <> $3 OR last_evaluation_id < $6
					OR observed_ms IS DISTINCT FROM CASE WHEN $4::bigint IS NULL THEN observed_ms ELSE greatest(observed_ms, $4) END
					OR mkt_c_milli IS DISTINCT FROM coalesce($5::integer, mkt_c_milli))`,
				existing[i].ID, start, end, c.ObservedMs, c.MKTCMilli, evaluationID, now)
			if err != nil {
				return fmt.Errorf("widen alert: %w", err)
			}
			existing[i].Start, existing[i].End = start, end
			res.AlertsUpdated += int(tag.RowsAffected())
			continue
		}
		var id uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO alerts (org_id, shipment_id, assignment_id, device_id, rule_id, rule, direction,
				episode_key, episode_start, episode_end, limit_ms, observed_ms, mkt_c_milli, engine_version,
				first_evaluation_id, last_evaluation_id, opened_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15, $16, $16)
			ON CONFLICT (assignment_id, rule_id, episode_key) DO NOTHING
			RETURNING id`,
			st.orgID, st.shipmentID, st.assignmentID, st.deviceID, c.RuleID, string(c.Rule), direction,
			c.Key, c.Start, c.End, c.LimitMs, c.ObservedMs, c.MKTCMilli, ev.EngineVersion, evaluationID, now).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // already open under this key
		}
		if err != nil {
			return fmt.Errorf("open alert: %w", err)
		}
		existing = append(existing, evaluator.Alert{ID: id.String(), RuleID: c.RuleID, Direction: c.Direction, Key: c.Key, Start: c.Start, End: c.End})
		res.AlertsOpened++
		if err := insertOutbox(ctx, tx, st.orgID, "alert.opened", "alert", id, alertOpened{
			AlertID: id, ShipmentID: st.shipmentID, AssignmentID: st.assignmentID, DeviceID: st.deviceID,
			RuleID: c.RuleID, Rule: string(c.Rule), Direction: direction, EpisodeKey: c.Key,
			EpisodeStart: c.Start, EpisodeEnd: c.End, EvaluationID: evaluationID, EngineVersion: ev.EngineVersion,
		}, now); err != nil {
			return err
		}
	}
	return nil
}

type alertOpened struct {
	AlertID       uuid.UUID `json:"alertId"`
	ShipmentID    uuid.UUID `json:"shipmentId"`
	AssignmentID  uuid.UUID `json:"assignmentId"`
	DeviceID      uuid.UUID `json:"deviceId"`
	RuleID        string    `json:"ruleId"`
	Rule          string    `json:"rule"`
	Direction     *string   `json:"direction,omitempty"`
	EpisodeKey    string    `json:"episodeKey"`
	EpisodeStart  time.Time `json:"episodeStart"`
	EpisodeEnd    time.Time `json:"episodeEnd"`
	EvaluationID  int64     `json:"evaluationId"`
	EngineVersion string    `json:"engineVersion"`
}

type postCloseData struct {
	ShipmentID      uuid.UUID `json:"shipmentId"`
	AssignmentID    uuid.UUID `json:"assignmentId"`
	DeviceID        uuid.UUID `json:"deviceId"`
	FirstReceivedAt time.Time `json:"firstReceivedAt"`
}

// postClose counts the period's readings received after the close. The
// first ones raise a shipment.post_close_data event; later ones only
// update the count.
func (s *EvaluationStore) postClose(ctx context.Context, tx pgx.Tx, st evalState, now time.Time, res *evaluator.StepResult) error {
	if st.closedAt == nil {
		return nil
	}
	to := *st.closedAt
	if st.period.To != nil {
		to = *st.period.To
	}
	var n int
	var first *time.Time
	if err := tx.QueryRow(ctx, `SELECT count(*), min(received_at) FROM readings
		WHERE org_id = $1 AND device_id = $2 AND measured_at >= $3 AND measured_at < $4 AND received_at > $5 AND received_at <= $6`,
		st.orgID, st.deviceID, st.period.From, to, *st.closedAt, now).Scan(&n, &first); err != nil {
		return fmt.Errorf("count post-close readings: %w", err)
	}
	if n <= st.postCloseReadings {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE evaluation_states SET post_close_readings = $2, post_close_first_at = coalesce(post_close_first_at, $3)
		WHERE assignment_id = $1`, st.assignmentID, n, first); err != nil {
		return fmt.Errorf("flag post-close data: %w", err)
	}
	res.PostCloseReadings = n - st.postCloseReadings
	if st.postCloseReadings == 0 {
		return insertOutbox(ctx, tx, st.orgID, "shipment.post_close_data", "shipment", st.shipmentID, postCloseData{
			ShipmentID: st.shipmentID, AssignmentID: st.assignmentID, DeviceID: st.deviceID, FirstReceivedAt: first.UTC(),
		}, now)
	}
	return nil
}

func insertOutbox(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, typ, aggregateType string, aggregateID uuid.UUID, payload any, at time.Time) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s event: %w", typ, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO outbox_events (org_id, type, aggregate_type, aggregate_id, payload, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, orgID, typ, aggregateType, aggregateID, b, at); err != nil {
		return fmt.Errorf("write %s event: %w", typ, err)
	}
	return nil
}
