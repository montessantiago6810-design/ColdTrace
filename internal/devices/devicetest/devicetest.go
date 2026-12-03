// Package devicetest provides in-memory fakes for the device registry.
package devicetest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
)

// Store is an in-memory devices.Store. InTx works on a copy that replaces
// the data only when fn succeeds, like a database transaction.
type Store struct {
	mu      sync.Mutex
	devices map[uuid.UUID]devices.Device
	hashes  map[uuid.UUID][32]byte
	// FailCommit makes the next InTx fail after fn succeeded.
	FailCommit error
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{devices: map[uuid.UUID]devices.Device{}, hashes: map[uuid.UUID][32]byte{}}
}

// CredentialHash returns the stored secret digest of a device.
func (s *Store) CredentialHash(id uuid.UUID) [32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hashes[id]
}

// Count returns the number of stored devices.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.devices)
}

type tx struct {
	devices map[uuid.UUID]devices.Device
	hashes  map[uuid.UUID][32]byte
}

// InTx implements devices.Store.
func (s *Store) InTx(_ context.Context, fn func(devices.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &tx{devices: map[uuid.UUID]devices.Device{}, hashes: map[uuid.UUID][32]byte{}}
	for k, v := range s.devices {
		t.devices[k] = v
	}
	for k, v := range s.hashes {
		t.hashes[k] = v
	}
	if err := fn(t); err != nil {
		return err
	}
	if s.FailCommit != nil {
		err := s.FailCommit
		s.FailCommit = nil
		return err
	}
	s.devices, s.hashes = t.devices, t.hashes
	return nil
}

func (t *tx) Create(_ context.Context, p devices.CreateParams) (devices.Device, error) {
	for _, d := range t.devices {
		if d.OrgID == p.OrgID && d.Serial == p.Serial {
			return devices.Device{}, devices.ErrDuplicate
		}
	}
	d := devices.Device{
		ID: uuid.New(), OrgID: p.OrgID, Serial: p.Serial, Kind: p.Kind, DisplayName: p.DisplayName,
		CalibrationDueOn: p.CalibrationDueOn, Status: devices.StatusActive, CreatedAt: time.Now().UTC(), CreatedBy: p.CreatedBy,
	}
	t.devices[d.ID] = d
	t.hashes[d.ID] = p.CredentialHash
	return d, nil
}

func (t *tx) Revoke(_ context.Context, orgID, id, by uuid.UUID, now time.Time) (devices.Device, error) {
	d, ok := t.devices[id]
	if !ok || d.OrgID != orgID {
		return devices.Device{}, devices.ErrNotFound
	}
	if d.Status == devices.StatusRevoked {
		return devices.Device{}, devices.ErrAlreadyRevoked
	}
	d.Status, d.RevokedAt, d.RevokedBy = devices.StatusRevoked, &now, &by
	t.devices[id] = d
	return d, nil
}

// List implements devices.Store.
func (s *Store) List(_ context.Context, orgID uuid.UUID, limit int) ([]devices.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []devices.Device{}
	for _, d := range s.devices {
		if d.OrgID == orgID {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b devices.Device) int { return strings.Compare(a.Serial, b.Serial) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Get implements devices.Store.
func (s *Store) Get(_ context.Context, orgID, id uuid.UUID) (devices.Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[id]
	if !ok || d.OrgID != orgID {
		return devices.Device{}, devices.ErrNotFound
	}
	return d, nil
}

// Broker is a fake broker.Provisioner that records clients.
type Broker struct {
	mu      sync.Mutex
	Clients map[string]Client // by username
	// Fail makes every call fail with this error.
	Fail error
}

// Client is a provisioned broker client.
type Client struct {
	Password string
	Topics   []string
}

// NewBroker returns an empty fake broker.
func NewBroker() *Broker { return &Broker{Clients: map[string]Client{}} }

// ProvisionDevice implements broker.Provisioner.
func (b *Broker) ProvisionDevice(_ context.Context, d broker.DeviceIdentity, password string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return b.Fail
	}
	if _, ok := b.Clients[d.Username()]; ok {
		return errors.New("Client already exists")
	}
	b.Clients[d.Username()] = Client{Password: password, Topics: d.Topics()}
	return nil
}

// RemoveDevice implements broker.Provisioner.
func (b *Broker) RemoveDevice(_ context.Context, d broker.DeviceIdentity) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return b.Fail
	}
	delete(b.Clients, d.Username())
	return nil
}

// Has reports whether a client exists for the device.
func (b *Broker) Has(d broker.DeviceIdentity) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.Clients[d.Username()]
	return ok
}
