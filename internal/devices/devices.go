// Package devices is the device registry: sensors and gateways, their
// calibration due dates and their broker credentials.
package devices

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
)

// Kind is the device type.
type Kind string

// Device kinds.
const (
	KindSensor  Kind = "sensor"
	KindGateway Kind = "gateway"
)

// Status is the registry status. Revocation is final.
type Status string

// Device statuses.
const (
	StatusActive  Status = "active"
	StatusRevoked Status = "revoked"
)

// Device is a registry entry. It never carries the device secret.
type Device struct {
	ID               uuid.UUID
	OrgID            uuid.UUID
	Serial           string
	Kind             Kind
	DisplayName      string
	CalibrationDueOn time.Time // date, UTC midnight
	Status           Status
	CreatedAt        time.Time
	CreatedBy        uuid.UUID
	RevokedAt        *time.Time
	RevokedBy        *uuid.UUID
}

// Identity is the broker identity of the device.
func (d Device) Identity() broker.DeviceIdentity {
	return broker.DeviceIdentity{OrgID: d.OrgID, DeviceID: d.ID}
}

// Calibration states derived from the due date.
const (
	CalibrationOK      = "ok"
	CalibrationDueSoon = "due_soon"
	CalibrationOverdue = "overdue"
)

// DueSoonWindow is how far ahead a calibration counts as due soon.
const DueSoonWindow = 30 * 24 * time.Hour

// CalibrationState classifies the due date against today (a UTC date).
// A device is overdue from the day after its due date.
func CalibrationState(due, today time.Time) string {
	due, today = dateOf(due), dateOf(today)
	switch {
	case today.After(due):
		return CalibrationOverdue
	case !today.Add(DueSoonWindow).Before(due):
		return CalibrationDueSoon
	default:
		return CalibrationOK
	}
}

func dateOf(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// NewDevice is the input to Register.
type NewDevice struct {
	Serial           string
	Kind             string
	DisplayName      string
	CalibrationDueOn string // YYYY-MM-DD
}

// CreateParams is what the store inserts.
type CreateParams struct {
	OrgID            uuid.UUID
	Serial           string
	Kind             Kind
	DisplayName      string
	CalibrationDueOn time.Time
	CredentialHash   [32]byte
	CreatedBy        uuid.UUID
}

// Errors returned by Service.
var (
	ErrNotFound       = errors.New("devices: not found")
	ErrDuplicate      = errors.New("devices: serial already registered in this organization")
	ErrAlreadyRevoked = errors.New("devices: already revoked")
	ErrBroker         = errors.New("devices: broker unavailable")
)

// ValidationError lists invalid input fields.
type ValidationError struct{ Fields map[string]string }

func (e *ValidationError) Error() string { return fmt.Sprintf("devices: invalid fields %v", e.Fields) }

// Tx is the store inside a transaction.
type Tx interface {
	Create(ctx context.Context, p CreateParams) (Device, error) // ErrDuplicate on a taken serial
	// Revoke marks an active device revoked; ErrNotFound if it does not
	// exist in the org, ErrAlreadyRevoked if it is revoked.
	Revoke(ctx context.Context, orgID, id, by uuid.UUID, now time.Time) (Device, error)
}

// Store persists devices.
type Store interface {
	// InTx runs fn in a transaction, committing only if it returns nil.
	InTx(ctx context.Context, fn func(Tx) error) error
	List(ctx context.Context, orgID uuid.UUID, limit int) ([]Device, error)
	Get(ctx context.Context, orgID, id uuid.UUID) (Device, error) // ErrNotFound
}

// Service registers and revokes devices.
type Service struct {
	store  Store
	broker broker.Provisioner
	now    func() time.Time
	logger *slog.Logger
}

// NewService builds a Service. now may be nil (time.Now).
func NewService(store Store, prov broker.Provisioner, now func() time.Time, logger *slog.Logger) *Service {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Service{store: store, broker: prov, now: now, logger: logger}
}

// Credentials are returned once, at registration.
type Credentials struct {
	Username string
	ClientID string
	Password string
	Topics   []string
}

var serialRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// MaxCalibrationAhead bounds how far in the future a due date may be.
const MaxCalibrationAhead = 5 * 366 * 24 * time.Hour

func (s *Service) validate(orgID, by uuid.UUID, in NewDevice) (CreateParams, error) {
	fields := map[string]string{}
	p := CreateParams{OrgID: orgID, CreatedBy: by}

	p.Serial = strings.TrimSpace(in.Serial)
	if !serialRe.MatchString(p.Serial) {
		fields["serial"] = "1–64 letters, digits, '.', '_' or '-', starting with a letter or digit"
	}
	switch Kind(in.Kind) {
	case KindSensor, KindGateway:
		p.Kind = Kind(in.Kind)
	default:
		fields["kind"] = "must be sensor or gateway"
	}
	p.DisplayName = strings.TrimSpace(in.DisplayName)
	if n := len([]rune(p.DisplayName)); n < 1 || n > 120 {
		fields["displayName"] = "1–120 characters"
	}
	due, err := time.Parse(time.DateOnly, in.CalibrationDueOn)
	today := dateOf(s.now())
	switch {
	case err != nil:
		fields["calibrationDueOn"] = "must be a date (YYYY-MM-DD)"
	case due.After(today.Add(MaxCalibrationAhead)):
		fields["calibrationDueOn"] = "must be within five years"
	default:
		// A past date is accepted: the device is registered as overdue
		// and its readings are flagged until it is recalibrated.
		p.CalibrationDueOn = due
	}
	if len(fields) > 0 {
		return CreateParams{}, &ValidationError{Fields: fields}
	}
	return p, nil
}

// Register stores the device and creates its broker client in one step:
// if the broker refuses, nothing is stored. The returned password is not
// kept anywhere in clear.
func (s *Service) Register(ctx context.Context, orgID, by uuid.UUID, in NewDevice) (Device, Credentials, error) {
	params, err := s.validate(orgID, by, in)
	if err != nil {
		return Device{}, Credentials{}, err
	}
	secret, hash, err := newSecret()
	if err != nil {
		return Device{}, Credentials{}, err
	}
	params.CredentialHash = hash

	var dev Device
	provisioned := false
	err = s.store.InTx(ctx, func(tx Tx) error {
		d, err := tx.Create(ctx, params)
		if err != nil {
			return err
		}
		if err := s.broker.ProvisionDevice(ctx, d.Identity(), secret); err != nil {
			return fmt.Errorf("%w: %w", ErrBroker, err)
		}
		provisioned = true
		dev = d
		return nil
	})
	if err != nil {
		if provisioned {
			// The commit failed after the broker accepted the client.
			if rmErr := s.broker.RemoveDevice(context.WithoutCancel(ctx), dev.Identity()); rmErr != nil {
				s.logger.ErrorContext(ctx, "remove broker client after failed commit",
					slog.String("device_id", dev.ID.String()), slog.Any("error", rmErr))
			}
		}
		return Device{}, Credentials{}, err
	}
	id := dev.Identity()
	return dev, Credentials{Username: id.Username(), ClientID: id.Username(), Password: secret, Topics: id.Topics()}, nil
}

// Revoke marks the device revoked and removes its broker client, which
// disconnects it. If the broker cannot be reached the device stays active,
// so the registry never claims a revocation the broker has not applied.
func (s *Service) Revoke(ctx context.Context, orgID, id, by uuid.UUID) (Device, error) {
	var dev Device
	err := s.store.InTx(ctx, func(tx Tx) error {
		d, err := tx.Revoke(ctx, orgID, id, by, s.now().UTC())
		if err != nil {
			return err
		}
		if err := s.broker.RemoveDevice(ctx, d.Identity()); err != nil {
			return fmt.Errorf("%w: %w", ErrBroker, err)
		}
		dev = d
		return nil
	})
	return dev, err
}

// MaxList bounds List.
const MaxList = 500

// List returns the organization's devices ordered by serial.
func (s *Service) List(ctx context.Context, orgID uuid.UUID) ([]Device, error) {
	return s.store.List(ctx, orgID, MaxList)
}

// Get returns one device of the organization.
func (s *Service) Get(ctx context.Context, orgID, id uuid.UUID) (Device, error) {
	return s.store.Get(ctx, orgID, id)
}

// Today returns the current UTC date (for calibration states).
func (s *Service) Today() time.Time { return dateOf(s.now()) }

// secretBytes is the entropy of a device secret.
const secretBytes = 32

// newSecret returns a random device secret and its SHA-256. The secret has
// 256 bits of entropy, so a fast hash is enough for later verification.
func newSecret() (string, [32]byte, error) {
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", [32]byte{}, fmt.Errorf("devices: read secret: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(b)
	return secret, sha256.Sum256([]byte(secret)), nil
}

// HashSecret is the digest stored for a device secret.
func HashSecret(secret string) [32]byte { return sha256.Sum256([]byte(secret)) }
