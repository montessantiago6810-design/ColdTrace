package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/alerts"
	"github.com/montessantiago6810-design/coldtrace/internal/auth"
)

// AlertStore implements alerts.Store, alerts.Escalator and
// alerts.RelayStore on PostgreSQL (migrations 00007 and 00008).
type AlertStore struct {
	pool *pgxpool.Pool
}

// NewAlertStore returns a store backed by pool.
func NewAlertStore(pool *pgxpool.Pool) *AlertStore {
	return &AlertStore{pool: pool}
}

var (
	_ alerts.Store      = (*AlertStore)(nil)
	_ alerts.Escalator  = (*AlertStore)(nil)
	_ alerts.RelayStore = (*AlertStore)(nil)
)

const alertColumns = `a.id, a.org_id, a.shipment_id, s.reference, a.assignment_id, a.device_id, d.serial,
	a.rule_id, a.rule, coalesce(a.direction, ''), a.episode_key, a.episode_start, a.episode_end,
	a.limit_ms, a.observed_ms, a.mkt_c_milli, a.engine_version,
	a.status, a.version, a.escalation_level, a.escalated_at, a.acknowledged_by, a.acknowledged_at, coalesce(a.ack_note, ''),
	a.resolved_by, a.resolved_at, coalesce(a.resolution_note, ''), a.opened_at, a.updated_at`

const alertFrom = ` FROM alerts a
	JOIN shipments s ON s.org_id = a.org_id AND s.id = a.shipment_id
	JOIN devices d ON d.org_id = a.org_id AND d.id = a.device_id`

func scanAlert(row pgx.Row) (alerts.Alert, error) {
	var a alerts.Alert
	var status string
	err := row.Scan(&a.ID, &a.OrgID, &a.ShipmentID, &a.ShipmentReference, &a.AssignmentID, &a.DeviceID, &a.DeviceSerial,
		&a.RuleID, &a.Rule, &a.Direction, &a.EpisodeKey, &a.EpisodeStart, &a.EpisodeEnd,
		&a.LimitMs, &a.ObservedMs, &a.MKTCMilli, &a.EngineVersion,
		&status, &a.Version, &a.EscalationLevel, &a.EscalatedAt, &a.AcknowledgedBy, &a.AcknowledgedAt, &a.AckNote,
		&a.ResolvedBy, &a.ResolvedAt, &a.ResolutionNote, &a.OpenedAt, &a.UpdatedAt)
	a.Status = alerts.Status(status)
	a.EpisodeStart, a.EpisodeEnd, a.OpenedAt, a.UpdatedAt = a.EpisodeStart.UTC(), a.EpisodeEnd.UTC(), a.OpenedAt.UTC(), a.UpdatedAt.UTC()
	a.EscalatedAt, a.AcknowledgedAt, a.ResolvedAt = utcPtr(a.EscalatedAt), utcPtr(a.AcknowledgedAt), utcPtr(a.ResolvedAt)
	return a, err
}

// List implements alerts.Store: newest opened first.
func (s *AlertStore) List(ctx context.Context, f alerts.ListFilter) ([]alerts.Alert, error) {
	var afterAt *time.Time
	var afterID *uuid.UUID
	if f.After != nil {
		afterAt, afterID = &f.After.OpenedAt, &f.After.ID
	}
	var status *string
	if f.Status != "" {
		v := string(f.Status)
		status = &v
	}
	rows, err := s.pool.Query(ctx, `SELECT `+alertColumns+alertFrom+`
		WHERE a.org_id = $1 AND ($2::text IS NULL OR a.status = $2) AND ($3::uuid IS NULL OR a.shipment_id = $3)
		  AND ($4::timestamptz IS NULL OR (a.opened_at, a.id) < ($4, $5::uuid))
		ORDER BY a.opened_at DESC, a.id DESC
		LIMIT $6`, f.OrgID, status, f.ShipmentID, afterAt, afterID, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("list alerts: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (alerts.Alert, error) { return scanAlert(row) })
	if err != nil {
		return nil, fmt.Errorf("list alerts: %w", err)
	}
	return out, nil
}

// Get implements alerts.Store.
func (s *AlertStore) Get(ctx context.Context, orgID, id uuid.UUID) (alerts.Detail, error) {
	return getAlert(ctx, s.pool, orgID, id, false)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func getAlert(ctx context.Context, q querier, orgID, id uuid.UUID, lock bool) (alerts.Detail, error) {
	sql := `SELECT ` + alertColumns + alertFrom + ` WHERE a.org_id = $1 AND a.id = $2`
	if lock {
		sql += ` FOR UPDATE OF a`
	}
	a, err := scanAlert(q.QueryRow(ctx, sql, orgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return alerts.Detail{}, alerts.ErrNotFound
	}
	if err != nil {
		return alerts.Detail{}, fmt.Errorf("get alert: %w", err)
	}
	d := alerts.Detail{Alert: a}
	if lock {
		return d, nil
	}
	rows, err := q.Query(ctx, `SELECT id, type, version, coalesce(level, 0), actor, coalesce(note, ''), at
		FROM alert_events WHERE alert_id = $1 ORDER BY id`, id)
	if err != nil {
		return alerts.Detail{}, fmt.Errorf("alert history: %w", err)
	}
	d.Events, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (alerts.Event, error) {
		var e alerts.Event
		var typ string
		err := row.Scan(&e.ID, &typ, &e.Version, &e.Level, &e.Actor, &e.Note, &e.At)
		e.Type, e.At = alerts.EventType(typ), e.At.UTC()
		return e, err
	})
	if err != nil {
		return alerts.Detail{}, fmt.Errorf("alert history: %w", err)
	}
	return d, nil
}

type alertChanged struct {
	AlertID    uuid.UUID `json:"alertId"`
	ShipmentID uuid.UUID `json:"shipmentId"`
	Status     string    `json:"status"`
	Version    int32     `json:"version"`
	By         uuid.UUID `json:"by"`
}

// Apply implements alerts.Store.
func (s *AlertStore) Apply(ctx context.Context, c alerts.Change) (alerts.Detail, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := getAlert(ctx, tx, c.OrgID, c.AlertID, true)
		if err != nil {
			return err
		}
		if cur.Version != c.ExpectedVersion {
			return alerts.ErrStaleVersion
		}
		to, err := alerts.Next(cur.Status, c.Action)
		if err != nil {
			return err
		}
		var note *string
		if c.Note != "" {
			note = &c.Note
		}
		event, outboxType := alerts.EventAcknowledged, alerts.TypeAlertAcknowledged
		switch c.Action {
		case alerts.ActionAcknowledge:
			_, err = tx.Exec(ctx, `UPDATE alerts SET status = $2, version = version + 1, acknowledged_by = $3, acknowledged_at = $4,
				ack_note = $5, updated_at = $4 WHERE id = $1`, c.AlertID, string(to), c.By, c.At, note)
		case alerts.ActionResolve:
			event, outboxType = alerts.EventResolved, alerts.TypeAlertResolved
			_, err = tx.Exec(ctx, `UPDATE alerts SET status = $2, version = version + 1, resolved_by = $3, resolved_at = $4,
				resolution_note = $5, updated_at = $4 WHERE id = $1`, c.AlertID, string(to), c.By, c.At, note)
		}
		if err != nil {
			return fmt.Errorf("%s alert: %w", c.Action, err)
		}
		version := cur.Version + 1
		if _, err := tx.Exec(ctx, `INSERT INTO alert_events (org_id, alert_id, type, version, actor, note, at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, c.OrgID, c.AlertID, string(event), version, c.By, note, c.At); err != nil {
			return fmt.Errorf("alert history: %w", err)
		}
		return insertOutbox(ctx, tx, c.OrgID, outboxType, "alert", c.AlertID, alertChanged{
			AlertID: c.AlertID, ShipmentID: cur.ShipmentID, Status: string(to), Version: version, By: c.By,
		}, c.At)
	})
	if err != nil {
		return alerts.Detail{}, err
	}
	return s.Get(ctx, c.OrgID, c.AlertID)
}

type alertEscalated struct {
	AlertID    uuid.UUID   `json:"alertId"`
	ShipmentID uuid.UUID   `json:"shipmentId"`
	Level      int         `json:"level"`
	Roles      []auth.Role `json:"roles"`
	OpenedAt   time.Time   `json:"openedAt"`
}

// Escalate implements alerts.Escalator. Each alert is raised in its own
// transaction holding its row lock, and the unique (alert, level) history
// index refuses a level reached twice, so racing alerters do no harm.
func (s *AlertStore) Escalate(ctx context.Context, p alerts.EscalationPolicy, now time.Time, limit int) (int, error) {
	if len(p.After) == 0 {
		return 0, nil
	}
	// The next level of each open alert is due when opened_at + After[level]
	// has passed (After is 1-based in SQL).
	rows, err := s.pool.Query(ctx, `SELECT id FROM alerts
		WHERE status = 'open' AND escalation_level < $2
		  AND opened_at + make_interval(secs => ($3::float8[])[escalation_level + 1]) <= $1
		ORDER BY opened_at, id LIMIT $4`, now, len(p.After), p.Seconds(), limit)
	if err != nil {
		return 0, fmt.Errorf("due escalations: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, fmt.Errorf("due escalations: %w", err)
	}
	total := 0
	var errs []error
	for _, id := range ids {
		n, err := s.escalateOne(ctx, id, p, now)
		total += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return total, errors.Join(errs...)
}

func (s *AlertStore) escalateOne(ctx context.Context, id uuid.UUID, p alerts.EscalationPolicy, now time.Time) (int, error) {
	raised := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		raised = 0
		var orgID, shipmentID uuid.UUID
		var status string
		var level int16
		var version int32
		var openedAt time.Time
		err := tx.QueryRow(ctx, `SELECT org_id, shipment_id, status, escalation_level, version, opened_at
			FROM alerts WHERE id = $1 FOR UPDATE SKIP LOCKED`, id).
			Scan(&orgID, &shipmentID, &status, &level, &version, &openedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // another alerter holds it
		}
		if err != nil {
			return fmt.Errorf("lock alert: %w", err)
		}
		due := p.DueLevel(openedAt.UTC(), now)
		if status != string(alerts.StatusOpen) || int(level) >= due {
			return nil // acknowledged or raised meanwhile
		}
		for l := int(level) + 1; l <= due; l++ {
			if _, err := tx.Exec(ctx, `INSERT INTO alert_events (org_id, alert_id, type, version, level, at)
				VALUES ($1, $2, 'escalated', $3, $4, $5)`, orgID, id, version, l, now); err != nil {
				return fmt.Errorf("escalation history: %w", err)
			}
			if err := insertOutbox(ctx, tx, orgID, alerts.TypeAlertEscalated, "alert", id, alertEscalated{
				AlertID: id, ShipmentID: shipmentID, Level: l, Roles: alerts.RolesFor(l), OpenedAt: openedAt.UTC(),
			}, now); err != nil {
				return err
			}
			raised++
		}
		if _, err := tx.Exec(ctx, `UPDATE alerts SET escalation_level = $2, escalated_at = $3, updated_at = $3 WHERE id = $1`,
			id, due, now); err != nil {
			return fmt.Errorf("escalate alert: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("escalate alert %s: %w", id, err)
	}
	return raised, nil
}

// PublishPending implements alerts.RelayStore.
func (s *AlertStore) PublishPending(ctx context.Context, limit int, now time.Time,
	handle func(context.Context, alerts.OutboxEvent) error,
) (int, error) {
	published := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		published = 0
		rows, err := tx.Query(ctx, `SELECT id, org_id, type, aggregate_type, aggregate_id, payload, created_at
			FROM outbox_events WHERE published_at IS NULL
			ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
		if err != nil {
			return fmt.Errorf("pending events: %w", err)
		}
		events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (alerts.OutboxEvent, error) {
			var e alerts.OutboxEvent
			err := row.Scan(&e.ID, &e.OrgID, &e.Type, &e.AggregateType, &e.AggregateID, &e.Payload, &e.CreatedAt)
			e.CreatedAt = e.CreatedAt.UTC()
			return e, err
		})
		if err != nil {
			return fmt.Errorf("pending events: %w", err)
		}
		var done []int64
		for _, e := range events {
			if ctx.Err() != nil {
				break
			}
			if handle(ctx, e) == nil {
				done = append(done, e.ID)
			}
		}
		if len(done) == 0 {
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE outbox_events SET published_at = $2 WHERE id = ANY($1) AND published_at IS NULL`, done, now)
		if err != nil {
			return fmt.Errorf("mark published: %w", err)
		}
		published = int(tag.RowsAffected())
		return nil
	})
	return published, err
}

// Recipients implements alerts.RelayStore.
func (s *AlertStore) Recipients(ctx context.Context, orgID uuid.UUID, roles []auth.Role) ([]alerts.Recipient, error) {
	names := make([]string, len(roles))
	for i, r := range roles {
		names[i] = string(r)
	}
	rows, err := s.pool.Query(ctx, `SELECT u.email, u.display_name FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = $1 AND m.roles && $2::text[] AND u.disabled_at IS NULL
		ORDER BY u.email`, orgID, names)
	if err != nil {
		return nil, fmt.Errorf("recipients: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (alerts.Recipient, error) {
		var r alerts.Recipient
		err := row.Scan(&r.Email, &r.Name)
		return r, err
	})
}

// ShipmentReference implements alerts.RelayStore.
func (s *AlertStore) ShipmentReference(ctx context.Context, orgID, shipmentID uuid.UUID) (string, error) {
	var ref string
	err := s.pool.QueryRow(ctx, `SELECT reference FROM shipments WHERE org_id = $1 AND id = $2`, orgID, shipmentID).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", alerts.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("shipment reference: %w", err)
	}
	return ref, nil
}
