// Package authtest provides an in-memory auth.Store for tests.
package authtest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
)

// FastParams keep password hashing cheap in tests. Never use in production.
var FastParams = auth.PasswordParams{MemoryKiB: 64, Time: 1, Threads: 1}

type session struct {
	auth.NewSession
	lastSeen time.Time
	revoked  bool
}

type org struct {
	id         uuid.UUID
	slug, name string
}

// Store is an in-memory auth.Store with the same semantics as the
// PostgreSQL implementation.
type Store struct {
	mu       sync.Mutex
	users    map[string]auth.User // by email
	orgs     map[string]org       // by slug
	members  map[uuid.UUID]map[string][]auth.Role
	sessions map[[32]byte]*session
	// failWith, when set, is returned by session and membership lookups
	// (a database outage).
	failWith error
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		users: map[string]auth.User{}, orgs: map[string]org{},
		members: map[uuid.UUID]map[string][]auth.Role{}, sessions: map[[32]byte]*session{},
	}
}

// AddOrg creates an organization and returns its ID.
func (s *Store) AddOrg(slug, name string) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := uuid.New()
	s.orgs[slug] = org{id: id, slug: slug, name: name}
	return id
}

// AddUser creates a user with password and roles per organization slug.
func (s *Store) AddUser(email, name, password string, roles map[string][]auth.Role) auth.User {
	hash, err := auth.HashPassword(password, FastParams)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u := auth.User{ID: uuid.New(), Email: auth.NormalizeEmail(email), DisplayName: name, PasswordHash: hash}
	s.users[u.Email] = u
	s.members[u.ID] = roles
	return u
}

// Disable disables a user.
func (s *Store) Disable(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[email]
	u.Disabled = true
	s.users[email] = u
}

// SetRoles replaces a user's roles in one organization; no roles removes
// the membership.
func (s *Store) SetRoles(email, slug string, roles []auth.Role) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[auth.NormalizeEmail(email)]
	if s.members[u.ID] == nil {
		s.members[u.ID] = map[string][]auth.Role{}
	}
	if len(roles) == 0 {
		delete(s.members[u.ID], slug)
		return
	}
	s.members[u.ID][slug] = roles
}

// FailLookups makes LiveSession, Membership and Memberships return err
// until it is called with nil, like a database that is unreachable.
func (s *Store) FailLookups(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWith = err
}

// SessionCount returns the number of stored sessions.
func (s *Store) SessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// UserByEmail implements auth.Store.
func (s *Store) UserByEmail(_ context.Context, email string) (auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[email]
	if !ok {
		return auth.User{}, auth.ErrInvalidCredentials
	}
	return u, nil
}

// CreateSession implements auth.Store.
func (s *Store) CreateSession(_ context.Context, n auth.NewSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[n.TokenHash] = &session{NewSession: n, lastSeen: n.CreatedAt}
	return nil
}

// LiveSession implements auth.Store.
func (s *Store) LiveSession(_ context.Context, h [32]byte, now, idleCutoff time.Time) (auth.LiveSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failWith != nil {
		return auth.LiveSession{}, s.failWith
	}
	ss, ok := s.sessions[h]
	if !ok || ss.revoked || !ss.ExpiresAt.After(now) || !ss.lastSeen.After(idleCutoff) {
		return auth.LiveSession{}, auth.ErrNoSession
	}
	for _, u := range s.users {
		if u.ID == ss.UserID {
			if u.Disabled {
				return auth.LiveSession{}, auth.ErrNoSession
			}
			return auth.LiveSession{
				UserID: u.ID, Email: u.Email, DisplayName: u.DisplayName, CSRFHash: ss.CSRFHash,
				LastSeenAt: ss.lastSeen, ExpiresAt: ss.ExpiresAt,
			}, nil
		}
	}
	return auth.LiveSession{}, auth.ErrNoSession
}

// TouchSession implements auth.Store.
func (s *Store) TouchSession(_ context.Context, h [32]byte, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss, ok := s.sessions[h]; ok && !ss.revoked && ss.lastSeen.Before(now) {
		ss.lastSeen = now
	}
	return nil
}

// RevokeSession implements auth.Store.
func (s *Store) RevokeSession(_ context.Context, h [32]byte, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss, ok := s.sessions[h]; ok {
		ss.revoked = true
	}
	return nil
}

// Memberships implements auth.Store.
func (s *Store) Memberships(_ context.Context, userID uuid.UUID) ([]auth.Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failWith != nil {
		return nil, s.failWith
	}
	out := []auth.Membership{}
	for slug, roles := range s.members[userID] {
		o := s.orgs[slug]
		out = append(out, auth.Membership{OrgID: o.id, OrgSlug: slug, OrgName: o.name, Roles: roles})
	}
	slices.SortFunc(out, func(a, b auth.Membership) int {
		if a.OrgSlug < b.OrgSlug {
			return -1
		}
		return 1
	})
	return out, nil
}

// Membership implements auth.Store.
func (s *Store) Membership(_ context.Context, userID uuid.UUID, slug string) (auth.Membership, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failWith != nil {
		return auth.Membership{}, s.failWith
	}
	roles, ok := s.members[userID][slug]
	o, exists := s.orgs[slug]
	if !ok || !exists || len(roles) == 0 {
		return auth.Membership{}, auth.ErrNotMember
	}
	return auth.Membership{OrgID: o.id, OrgSlug: slug, OrgName: o.name, Roles: roles}, nil
}
