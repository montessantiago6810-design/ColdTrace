package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

// AuthStore implements auth.Store on PostgreSQL.
type AuthStore struct {
	q *db.Queries
}

// NewAuthStore wraps pool.
func NewAuthStore(pool *pgxpool.Pool) *AuthStore {
	return &AuthStore{q: db.New(pool)}
}

var _ auth.Store = (*AuthStore)(nil)

// UserByEmail implements auth.Store.
func (s *AuthStore) UserByEmail(ctx context.Context, email string) (auth.User, error) {
	u, err := s.q.GetUserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.User{}, auth.ErrInvalidCredentials
	}
	if err != nil {
		return auth.User{}, fmt.Errorf("get user: %w", err)
	}
	return auth.User{ID: u.ID, Email: u.Email, DisplayName: u.DisplayName, PasswordHash: u.PasswordHash, Disabled: u.DisabledAt != nil}, nil
}

// CreateSession implements auth.Store.
func (s *AuthStore) CreateSession(ctx context.Context, n auth.NewSession) error {
	return s.q.CreateSession(ctx, db.CreateSessionParams{
		TokenHash: n.TokenHash[:], UserID: n.UserID, CsrfHash: n.CSRFHash[:], CreatedAt: n.CreatedAt, ExpiresAt: n.ExpiresAt,
	})
}

// LiveSession implements auth.Store.
func (s *AuthStore) LiveSession(ctx context.Context, tokenHash [32]byte, now, idleCutoff time.Time) (auth.LiveSession, error) {
	row, err := s.q.GetLiveSession(ctx, db.GetLiveSessionParams{TokenHash: tokenHash[:], Now: now, IdleCutoff: idleCutoff})
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.LiveSession{}, auth.ErrNoSession
	}
	if err != nil {
		return auth.LiveSession{}, fmt.Errorf("get session: %w", err)
	}
	out := auth.LiveSession{
		UserID: row.UserID, Email: row.Email, DisplayName: row.DisplayName, LastSeenAt: row.LastSeenAt, ExpiresAt: row.ExpiresAt,
	}
	copy(out.CSRFHash[:], row.CsrfHash)
	return out, nil
}

// TouchSession implements auth.Store.
func (s *AuthStore) TouchSession(ctx context.Context, tokenHash [32]byte, now time.Time) error {
	return s.q.TouchSession(ctx, db.TouchSessionParams{TokenHash: tokenHash[:], Now: now})
}

// RevokeSession implements auth.Store.
func (s *AuthStore) RevokeSession(ctx context.Context, tokenHash [32]byte, now time.Time) error {
	return s.q.RevokeSession(ctx, db.RevokeSessionParams{TokenHash: tokenHash[:], Now: now})
}

// Memberships implements auth.Store.
func (s *AuthStore) Memberships(ctx context.Context, userID uuid.UUID) ([]auth.Membership, error) {
	rows, err := s.q.ListMembershipsForUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list memberships: %w", err)
	}
	out := make([]auth.Membership, 0, len(rows))
	for _, r := range rows {
		roles, err := auth.ParseRoles(r.Roles)
		if err != nil {
			return nil, err
		}
		out = append(out, auth.Membership{OrgID: r.OrgID, OrgSlug: r.OrgSlug, OrgName: r.OrgName, Roles: roles})
	}
	return out, nil
}

// Membership implements auth.Store.
func (s *AuthStore) Membership(ctx context.Context, userID uuid.UUID, orgSlug string) (auth.Membership, error) {
	r, err := s.q.GetMembershipBySlug(ctx, db.GetMembershipBySlugParams{UserID: userID, OrgSlug: orgSlug})
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Membership{}, auth.ErrNotMember
	}
	if err != nil {
		return auth.Membership{}, fmt.Errorf("get membership: %w", err)
	}
	roles, err := auth.ParseRoles(r.Roles)
	if err != nil {
		return auth.Membership{}, err
	}
	return auth.Membership{OrgID: r.OrgID, OrgSlug: r.OrgSlug, OrgName: r.OrgName, Roles: roles}, nil
}

// Member is one row of an organization's member list.
type Member struct {
	UserID      uuid.UUID
	Email       string
	DisplayName string
	Roles       []auth.Role
	Since       time.Time
}

// OrgMembers lists the members of an organization by email.
func (s *AuthStore) OrgMembers(ctx context.Context, orgID uuid.UUID) ([]Member, error) {
	rows, err := s.q.ListOrgMembers(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	out := make([]Member, 0, len(rows))
	for _, r := range rows {
		roles, err := auth.ParseRoles(r.Roles)
		if err != nil {
			return nil, err
		}
		out = append(out, Member{UserID: r.ID, Email: r.Email, DisplayName: r.DisplayName, Roles: roles, Since: r.CreatedAt})
	}
	return out, nil
}
