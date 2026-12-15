package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/shipments"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// ShipmentStore implements shipments.Store on PostgreSQL.
type ShipmentStore struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewShipmentStore wraps pool.
func NewShipmentStore(pool *pgxpool.Pool) *ShipmentStore {
	return &ShipmentStore{pool: pool, q: db.New(pool)}
}

var _ shipments.Store = (*ShipmentStore)(nil)

func (s *ShipmentStore) inTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(s.q.WithTx(tx)) })
}

// inShipmentTx is inTx with the raw transaction too (assignment queries).
func (s *ShipmentStore) inShipmentTx(ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(tx, s.q.WithTx(tx)) })
}

func isConstraint(err error, name string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == name
}

// CreateProfile implements shipments.Store.
func (s *ShipmentStore) CreateProfile(ctx context.Context, p shipments.CreateProfileParams) (shipments.ProfileDetail, error) {
	var out shipments.ProfileDetail
	err := s.inTx(ctx, func(q *db.Queries) error {
		prof, err := q.CreateProductProfile(ctx, db.CreateProductProfileParams{OrgID: p.OrgID, Code: p.Code, Name: p.Name, CreatedBy: p.CreatedBy})
		if isConstraint(err, "product_profiles_org_code_key") {
			return shipments.ErrDuplicateCode
		}
		if err != nil {
			return fmt.Errorf("create profile: %w", err)
		}
		v, err := q.InsertProfileVersion(ctx, versionParams(prof.ID, 1, p.OrgID, p.Limits, p.Note, p.CreatedBy))
		if err != nil {
			return fmt.Errorf("insert profile version: %w", err)
		}
		out = shipments.ProfileDetail{Profile: toProfile(prof, v), Versions: []shipments.ProfileVersion{toProfileVersion(v)}}
		return nil
	})
	return out, err
}

// AddProfileVersion implements shipments.Store.
func (s *ShipmentStore) AddProfileVersion(ctx context.Context, p shipments.AddVersionParams) (shipments.ProfileDetail, error) {
	var out shipments.ProfileDetail
	err := s.inTx(ctx, func(q *db.Queries) error {
		cur, err := q.LockProductProfile(ctx, db.LockProductProfileParams{OrgID: p.OrgID, ID: p.ProfileID})
		if errors.Is(err, pgx.ErrNoRows) {
			return shipments.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock profile: %w", err)
		}
		if cur.LatestVersion != p.BaseVersion {
			return shipments.ErrStaleVersion
		}
		latest, err := q.GetProfileVersion(ctx, db.GetProfileVersionParams{OrgID: p.OrgID, ProfileID: p.ProfileID, Version: cur.LatestVersion})
		if err != nil {
			return fmt.Errorf("get latest version: %w", err)
		}
		if toLimits(latest).Equal(p.Limits) {
			return shipments.ErrUnchanged
		}
		if _, err := q.BumpProfileVersion(ctx, db.BumpProfileVersionParams{
			Now: time.Now().UTC(), OrgID: p.OrgID, ID: p.ProfileID, BaseVersion: p.BaseVersion,
		}); err != nil {
			return fmt.Errorf("bump profile version: %w", err)
		}
		if _, err := q.InsertProfileVersion(ctx, versionParams(p.ProfileID, p.BaseVersion+1, p.OrgID, p.Limits, p.Note, p.CreatedBy)); err != nil {
			return fmt.Errorf("insert profile version: %w", err)
		}
		out, err = getProfile(ctx, q, p.OrgID, p.ProfileID)
		return err
	})
	return out, err
}

// ListProfiles implements shipments.Store.
func (s *ShipmentStore) ListProfiles(ctx context.Context, orgID uuid.UUID, limit int) ([]shipments.Profile, error) {
	rows, err := s.q.ListProductProfiles(ctx, db.ListProductProfilesParams{OrgID: orgID, MaxRows: int32(min(limit, shipments.MaxProfiles))}) //nolint:gosec // bounded
	if err != nil {
		return nil, fmt.Errorf("list profiles: %w", err)
	}
	out := make([]shipments.Profile, len(rows))
	for i, r := range rows {
		out[i] = toProfile(r.ProductProfile, r.ProductProfileVersion)
	}
	return out, nil
}

// GetProfile implements shipments.Store.
func (s *ShipmentStore) GetProfile(ctx context.Context, orgID, id uuid.UUID) (shipments.ProfileDetail, error) {
	return getProfile(ctx, s.q, orgID, id)
}

func getProfile(ctx context.Context, q *db.Queries, orgID, id uuid.UUID) (shipments.ProfileDetail, error) {
	prof, err := q.GetProductProfile(ctx, db.GetProductProfileParams{OrgID: orgID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return shipments.ProfileDetail{}, shipments.ErrNotFound
	}
	if err != nil {
		return shipments.ProfileDetail{}, fmt.Errorf("get profile: %w", err)
	}
	rows, err := q.ListProfileVersions(ctx, db.ListProfileVersionsParams{OrgID: orgID, ProfileID: id})
	if err != nil {
		return shipments.ProfileDetail{}, fmt.Errorf("list profile versions: %w", err)
	}
	if len(rows) == 0 || rows[0].Version != prof.LatestVersion {
		return shipments.ProfileDetail{}, fmt.Errorf("profile %s: latest version %d missing", id, prof.LatestVersion)
	}
	out := shipments.ProfileDetail{Profile: toProfile(prof, rows[0]), Versions: make([]shipments.ProfileVersion, len(rows))}
	for i, r := range rows {
		out.Versions[i] = toProfileVersion(r)
	}
	return out, nil
}

// CreateShipment implements shipments.Store.
func (s *ShipmentStore) CreateShipment(ctx context.Context, p shipments.CreateShipmentParams) (shipments.Detail, error) {
	var out shipments.Detail
	err := s.inShipmentTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		prof, err := q.ShareLockProductProfile(ctx, db.ShareLockProductProfileParams{OrgID: p.OrgID, ID: p.ProfileID})
		if errors.Is(err, pgx.ErrNoRows) {
			return shipments.ErrProfileNotFound
		}
		if err != nil {
			return fmt.Errorf("lock profile: %w", err)
		}
		row, err := q.CreateShipment(ctx, db.CreateShipmentParams{
			OrgID: p.OrgID, Reference: p.Reference, ProfileID: p.ProfileID, ProfileVersion: prof.LatestVersion,
			PlannedStart: p.PlannedStart, PlannedEnd: p.PlannedEnd, CreatedBy: p.CreatedBy, Now: p.At,
		})
		if isConstraint(err, "shipments_org_reference_key") {
			return shipments.ErrDuplicateRef
		}
		if err != nil {
			return fmt.Errorf("create shipment: %w", err)
		}
		for _, l := range p.Legs {
			if err := q.InsertShipmentLeg(ctx, db.InsertShipmentLegParams{
				ShipmentID: row.ID, Seq: l.Seq, OrgID: p.OrgID, Origin: l.Origin, Destination: l.Destination,
				Mode: string(l.Mode), PlannedDeparture: l.PlannedDeparture, PlannedArrival: l.PlannedArrival,
			}); err != nil {
				return fmt.Errorf("insert leg %d: %w", l.Seq, err)
			}
		}
		if err := q.InsertShipmentEvent(ctx, db.InsertShipmentEventParams{
			ShipmentID: row.ID, Version: 1, OrgID: p.OrgID, Action: string(shipments.ActionCreate),
			ToStatus: row.Status, At: p.At, Actor: p.CreatedBy,
		}); err != nil {
			return fmt.Errorf("insert create event: %w", err)
		}
		out, err = getShipment(ctx, tx, q, p.OrgID, row.ID)
		return err
	})
	return out, err
}

// ListShipments implements shipments.Store.
func (s *ShipmentStore) ListShipments(ctx context.Context, f shipments.ListFilter) ([]shipments.Shipment, error) {
	arg := db.ListShipmentsParams{OrgID: f.OrgID, MaxRows: int32(min(f.Limit, shipments.MaxPageSize))} //nolint:gosec // bounded
	if f.Status != "" {
		arg.Status = pgtype.Text{String: string(f.Status), Valid: true}
	}
	arg.Mode, arg.Origin, arg.Destination, arg.AlertRule = optText(string(f.Mode)), optText(f.Origin), optText(f.Destination), optText(f.AlertRule)
	arg.PlannedFrom, arg.PlannedBefore = f.PlannedFrom, f.PlannedBefore
	if f.After != nil {
		at, id := f.After.CreatedAt, f.After.ID
		arg.AfterCreatedAt, arg.AfterID = &at, &id
	}
	rows, err := s.q.ListShipments(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("list shipments: %w", err)
	}
	out := make([]shipments.Shipment, len(rows))
	for i, r := range rows {
		out[i] = toShipment(r)
	}
	return out, nil
}

// GetShipment implements shipments.Store.
func (s *ShipmentStore) GetShipment(ctx context.Context, orgID, id uuid.UUID) (shipments.Detail, error) {
	// One snapshot, so the shipment, legs and events agree.
	var out shipments.Detail
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		out, err = getShipment(ctx, tx, s.q.WithTx(tx), orgID, id)
		return err
	})
	return out, err
}

// Transition implements shipments.Store.
func (s *ShipmentStore) Transition(ctx context.Context, p shipments.TransitionParams) (shipments.Detail, error) {
	var out shipments.Detail
	err := s.inShipmentTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		cur, err := q.LockShipment(ctx, db.LockShipmentParams{OrgID: p.OrgID, ID: p.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return shipments.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock shipment: %w", err)
		}
		if cur.Version != p.ExpectedVersion {
			return shipments.ErrStaleVersion
		}
		from := shipments.Status(cur.Status)
		to, err := shipments.Next(from, p.Action)
		if err != nil {
			return err
		}
		// The shipment cannot end before it started (server clocks only
		// move forward, but keep the invariant explicit).
		at := p.At
		if cur.ActualStart != nil && at.Before(*cur.ActualStart) {
			at = *cur.ActualStart
		}
		if cur.ActualEnd != nil && at.Before(*cur.ActualEnd) {
			at = *cur.ActualEnd
		}
		var row db.Shipment
		switch p.Action {
		case shipments.ActionStart:
			row, err = q.StartShipment(ctx, db.StartShipmentParams{At: at, OrgID: p.OrgID, ID: p.ID, ExpectedVersion: p.ExpectedVersion})
		case shipments.ActionDeliver:
			row, err = q.DeliverShipment(ctx, db.DeliverShipmentParams{At: at, OrgID: p.OrgID, ID: p.ID, ExpectedVersion: p.ExpectedVersion})
		case shipments.ActionClose:
			row, err = q.CloseShipment(ctx, db.CloseShipmentParams{At: at, OrgID: p.OrgID, ID: p.ID, ExpectedVersion: p.ExpectedVersion})
		case shipments.ActionCancel:
			row, err = q.CancelShipment(ctx, db.CancelShipmentParams{At: at, Reason: p.Reason, OrgID: p.OrgID, ID: p.ID, ExpectedVersion: p.ExpectedVersion})
		default:
			return shipments.ErrInvalidTransition
		}
		if err != nil {
			return fmt.Errorf("%s shipment: %w", p.Action, err)
		}
		if err := q.InsertShipmentEvent(ctx, db.InsertShipmentEventParams{
			ShipmentID: row.ID, Version: row.Version, OrgID: p.OrgID, Action: string(p.Action),
			FromStatus: pgtype.Text{String: string(from), Valid: true}, ToStatus: string(to),
			Reason: pgtype.Text{String: p.Reason, Valid: p.Reason != ""}, At: at, Actor: p.By,
		}); err != nil {
			return fmt.Errorf("insert %s event: %w", p.Action, err)
		}
		// Readings after delivery or cancellation no longer belong to the
		// shipment: close every period still running.
		if p.Action == shipments.ActionDeliver || p.Action == shipments.ActionCancel {
			if err := endOpenAssignments(ctx, tx, p.OrgID, p.ID, p.By, at); err != nil {
				return err
			}
		}
		out, err = getShipment(ctx, tx, q, p.OrgID, p.ID)
		return err
	})
	return out, err
}

func getShipment(ctx context.Context, tx db.DBTX, q *db.Queries, orgID, id uuid.UUID) (shipments.Detail, error) {
	row, err := q.GetShipment(ctx, db.GetShipmentParams{OrgID: orgID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return shipments.Detail{}, shipments.ErrNotFound
	}
	if err != nil {
		return shipments.Detail{}, fmt.Errorf("get shipment: %w", err)
	}
	prof, err := q.GetProductProfile(ctx, db.GetProductProfileParams{OrgID: orgID, ID: row.ProfileID})
	if err != nil {
		return shipments.Detail{}, fmt.Errorf("get shipment profile: %w", err)
	}
	ver, err := q.GetProfileVersion(ctx, db.GetProfileVersionParams{OrgID: orgID, ProfileID: row.ProfileID, Version: row.ProfileVersion})
	if err != nil {
		return shipments.Detail{}, fmt.Errorf("get shipment profile version: %w", err)
	}
	legs, err := q.ListShipmentLegs(ctx, db.ListShipmentLegsParams{OrgID: orgID, ShipmentID: id})
	if err != nil {
		return shipments.Detail{}, fmt.Errorf("list legs: %w", err)
	}
	events, err := q.ListShipmentEvents(ctx, db.ListShipmentEventsParams{OrgID: orgID, ShipmentID: id})
	if err != nil {
		return shipments.Detail{}, fmt.Errorf("list events: %w", err)
	}
	assignments, err := listAssignments(ctx, tx, orgID, id)
	if err != nil {
		return shipments.Detail{}, err
	}
	d := shipments.Detail{
		Shipment: toShipment(row),
		Profile: shipments.ProfileSnapshot{
			Code: prof.Code, Name: prof.Name, Version: toProfileVersion(ver), LatestVersion: prof.LatestVersion,
		},
		Legs:        make([]shipments.Leg, len(legs)),
		Events:      make([]shipments.Event, len(events)),
		Assignments: assignments,
	}
	for i, l := range legs {
		d.Legs[i] = shipments.Leg{
			Seq: l.Seq, Origin: l.Origin, Destination: l.Destination, Mode: shipments.Mode(l.Mode),
			PlannedDeparture: l.PlannedDeparture.UTC(), PlannedArrival: l.PlannedArrival.UTC(),
		}
	}
	for i, e := range events {
		d.Events[i] = shipments.Event{
			Version: e.Version, Action: shipments.Action(e.Action), From: shipments.Status(e.FromStatus.String),
			To: shipments.Status(e.ToStatus), Reason: e.Reason.String, At: e.At.UTC(), Actor: e.Actor,
		}
	}
	return d, nil
}

func versionParams(profileID uuid.UUID, version int32, orgID uuid.UUID, l shipments.Limits, note string, by uuid.UUID) db.InsertProfileVersionParams {
	p := db.InsertProfileVersionParams{
		ProfileID: profileID, Version: version, OrgID: orgID,
		MinCMilli: l.MinCMilli, MaxCMilli: l.MaxCMilli, MaxExcursionMin: l.MaxExcursionMin, MaxCumulativeMin: l.MaxCumulativeMin,
		ActivationEnergyJPerMol: l.ActivationEnergyJPerMol, ChangeNote: note, CreatedBy: by,
	}
	if l.MKTLimitCMilli != nil {
		p.MktLimitCMilli = pgtype.Int4{Int32: *l.MKTLimitCMilli, Valid: true}
	}
	return p
}

func toLimits(v db.ProductProfileVersion) shipments.Limits {
	l := shipments.Limits{
		MinCMilli: v.MinCMilli, MaxCMilli: v.MaxCMilli, MaxExcursionMin: v.MaxExcursionMin,
		MaxCumulativeMin: v.MaxCumulativeMin, ActivationEnergyJPerMol: v.ActivationEnergyJPerMol,
	}
	if v.MktLimitCMilli.Valid {
		m := v.MktLimitCMilli.Int32
		l.MKTLimitCMilli = &m
	}
	return l
}

func toProfileVersion(v db.ProductProfileVersion) shipments.ProfileVersion {
	return shipments.ProfileVersion{
		ProfileID: v.ProfileID, Version: v.Version, Limits: toLimits(v), ChangeNote: v.ChangeNote,
		CreatedAt: v.CreatedAt.UTC(), CreatedBy: v.CreatedBy,
	}
}

func toProfile(p db.ProductProfile, latest db.ProductProfileVersion) shipments.Profile {
	return shipments.Profile{
		ID: p.ID, OrgID: p.OrgID, Code: p.Code, Name: p.Name, LatestVersion: p.LatestVersion,
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(), Latest: toProfileVersion(latest),
	}
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func toShipment(r db.Shipment) shipments.Shipment {
	return shipments.Shipment{
		ID: r.ID, OrgID: r.OrgID, Reference: r.Reference, ProfileID: r.ProfileID, ProfileVersion: r.ProfileVersion,
		Status: shipments.Status(r.Status), PlannedStart: r.PlannedStart.UTC(), PlannedEnd: r.PlannedEnd.UTC(),
		ActualStart: utcPtr(r.ActualStart), ActualEnd: utcPtr(r.ActualEnd), ClosedAt: utcPtr(r.ClosedAt),
		CanceledAt: utcPtr(r.CanceledAt), CancelReason: r.CancelReason.String, Version: r.Version,
		CreatedAt: r.CreatedAt.UTC(), CreatedBy: r.CreatedBy, UpdatedAt: r.UpdatedAt.UTC(),
	}
}

// optText maps "" to SQL NULL (no condition).
func optText(s string) pgtype.Text {
	return pgtype.Text{String: s, Valid: s != ""}
}
