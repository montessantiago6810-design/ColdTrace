package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// DeviceStore implements devices.Store on PostgreSQL.
type DeviceStore struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewDeviceStore wraps pool.
func NewDeviceStore(pool *pgxpool.Pool) *DeviceStore {
	return &DeviceStore{pool: pool, q: db.New(pool)}
}

var _ devices.Store = (*DeviceStore)(nil)

// InTx implements devices.Store.
func (s *DeviceStore) InTx(ctx context.Context, fn func(devices.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(deviceTx{q: s.q.WithTx(tx)})
	})
}

// List implements devices.Store.
func (s *DeviceStore) List(ctx context.Context, orgID uuid.UUID, limit int) ([]devices.Device, error) {
	rows, err := s.q.ListDevices(ctx, db.ListDevicesParams{OrgID: orgID, MaxRows: int32(min(limit, devices.MaxList))}) //nolint:gosec // bounded by MaxList
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	out := make([]devices.Device, len(rows))
	for i, r := range rows {
		out[i] = toDevice(r)
	}
	return out, nil
}

// Get implements devices.Store.
func (s *DeviceStore) Get(ctx context.Context, orgID, id uuid.UUID) (devices.Device, error) {
	return getDevice(ctx, s.q, orgID, id)
}

type deviceTx struct{ q *db.Queries }

func (t deviceTx) Create(ctx context.Context, p devices.CreateParams) (devices.Device, error) {
	row, err := t.q.CreateDevice(ctx, db.CreateDeviceParams{
		OrgID: p.OrgID, Serial: p.Serial, Kind: string(p.Kind), DisplayName: p.DisplayName,
		CalibrationDueOn: p.CalibrationDueOn, CredentialHash: p.CredentialHash[:], CreatedBy: p.CreatedBy,
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "devices_org_serial_key" {
		return devices.Device{}, devices.ErrDuplicate
	}
	if err != nil {
		return devices.Device{}, fmt.Errorf("create device: %w", err)
	}
	return toDevice(row), nil
}

func (t deviceTx) Revoke(ctx context.Context, orgID, id, by uuid.UUID, now time.Time) (devices.Device, error) {
	// Lock first so concurrent revocations of one device serialize and the
	// loser sees the revoked row.
	cur, err := t.q.LockDevice(ctx, db.LockDeviceParams{OrgID: orgID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return devices.Device{}, devices.ErrNotFound
	}
	if err != nil {
		return devices.Device{}, fmt.Errorf("lock device: %w", err)
	}
	if cur.Status != string(devices.StatusActive) {
		return devices.Device{}, devices.ErrAlreadyRevoked
	}
	row, err := t.q.RevokeDevice(ctx, db.RevokeDeviceParams{Now: now, RevokedBy: by, OrgID: orgID, ID: id})
	if err != nil {
		return devices.Device{}, fmt.Errorf("revoke device: %w", err)
	}
	return toDevice(row), nil
}

func getDevice(ctx context.Context, q *db.Queries, orgID, id uuid.UUID) (devices.Device, error) {
	row, err := q.GetDevice(ctx, db.GetDeviceParams{OrgID: orgID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return devices.Device{}, devices.ErrNotFound
	}
	if err != nil {
		return devices.Device{}, fmt.Errorf("get device: %w", err)
	}
	return toDevice(row), nil
}

func toDevice(r db.Device) devices.Device {
	return devices.Device{
		ID: r.ID, OrgID: r.OrgID, Serial: r.Serial, Kind: devices.Kind(r.Kind), DisplayName: r.DisplayName,
		CalibrationDueOn: r.CalibrationDueOn, Status: devices.Status(r.Status), CreatedAt: r.CreatedAt,
		CreatedBy: r.CreatedBy, RevokedAt: r.RevokedAt, RevokedBy: r.RevokedBy,
	}
}
