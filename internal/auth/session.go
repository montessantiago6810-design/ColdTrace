package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Errors returned by Service.
var (
	ErrInvalidCredentials = errors.New("auth: invalid email or password")
	ErrNoSession          = errors.New("auth: no live session")
	ErrNotMember          = errors.New("auth: not a member of the organization")
)

// User is the account behind a session.
type User struct {
	ID           uuid.UUID
	Email        string
	DisplayName  string
	PasswordHash string
	Disabled     bool
}

// Membership is a user's roles in one organization.
type Membership struct {
	OrgID   uuid.UUID
	OrgSlug string
	OrgName string
	Roles   []Role
}

// NewSession is the row written at login. Only digests are stored.
type NewSession struct {
	TokenHash [32]byte
	CSRFHash  [32]byte
	UserID    uuid.UUID
	CreatedAt time.Time
	ExpiresAt time.Time
}

// LiveSession is a session that passed the expiry and idle checks.
type LiveSession struct {
	UserID      uuid.UUID
	Email       string
	DisplayName string
	CSRFHash    [32]byte
	LastSeenAt  time.Time
	ExpiresAt   time.Time
}

// Store is the persistence Service needs. internal/store implements it on
// PostgreSQL.
type Store interface {
	UserByEmail(ctx context.Context, email string) (User, error) // ErrInvalidCredentials when missing
	CreateSession(ctx context.Context, s NewSession) error
	// LiveSession returns ErrNoSession unless the session exists, is not
	// revoked, expires after now, was seen after idleCutoff and its user
	// is enabled.
	LiveSession(ctx context.Context, tokenHash [32]byte, now, idleCutoff time.Time) (LiveSession, error)
	TouchSession(ctx context.Context, tokenHash [32]byte, now time.Time) error
	RevokeSession(ctx context.Context, tokenHash [32]byte, now time.Time) error
	Memberships(ctx context.Context, userID uuid.UUID) ([]Membership, error)
	// Membership returns ErrNotMember when the user has no roles in the
	// organization or the organization does not exist.
	Membership(ctx context.Context, userID uuid.UUID, orgSlug string) (Membership, error)
}

// Policy configures session lifetimes.
type Policy struct {
	// MaxAge is the absolute lifetime of a session.
	MaxAge time.Duration
	// IdleTimeout ends a session that has not been used for this long.
	IdleTimeout time.Duration
	// TouchInterval limits how often last_seen_at is written.
	TouchInterval time.Duration
}

// DefaultPolicy covers one working shift: 12 h absolute, 2 h idle.
var DefaultPolicy = Policy{MaxAge: 12 * time.Hour, IdleTimeout: 2 * time.Hour, TouchInterval: time.Minute}

// Service logs users in and resolves sessions.
type Service struct {
	store  Store
	policy Policy
	params PasswordParams
	now    func() time.Time

	dummyOnce sync.Once
	dummyHash string
}

// NewService builds a Service. now may be nil (time.Now).
func NewService(store Store, policy Policy, params PasswordParams, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, policy: policy, params: params, now: now}
}

// Principal is the authenticated caller of a request.
type Principal struct {
	UserID      uuid.UUID
	Email       string
	DisplayName string
	ExpiresAt   time.Time

	tokenHash [32]byte
	csrfHash  [32]byte
}

// Issued is returned by Login. Token goes into the cookie; CSRFToken is
// returned to the client, which sends it back in the X-CSRF-Token header.
type Issued struct {
	Token     string
	CSRFToken string
	Principal Principal
}

// NormalizeEmail trims and lower-cases an email address.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// Login checks the credentials and creates a session. Unknown emails,
// disabled users and wrong passwords all return ErrInvalidCredentials after
// the same hashing work.
func (s *Service) Login(ctx context.Context, email, password string) (Issued, error) {
	if len(password) > MaxPasswordLen {
		return Issued{}, ErrInvalidCredentials
	}
	user, err := s.store.UserByEmail(ctx, NormalizeEmail(email))
	switch {
	case errors.Is(err, ErrInvalidCredentials):
		_, _ = VerifyPassword(s.dummy(), password)
		return Issued{}, ErrInvalidCredentials
	case err != nil:
		return Issued{}, err
	}
	ok, err := VerifyPassword(user.PasswordHash, password)
	if err != nil {
		return Issued{}, fmt.Errorf("auth: stored hash for user %s: %w", user.ID, err)
	}
	if !ok || user.Disabled {
		return Issued{}, ErrInvalidCredentials
	}

	token, tokenHash, err := newToken()
	if err != nil {
		return Issued{}, err
	}
	csrf, csrfHash, err := newToken()
	if err != nil {
		return Issued{}, err
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	expires := now.Add(s.policy.MaxAge)
	if err := s.store.CreateSession(ctx, NewSession{
		TokenHash: tokenHash, CSRFHash: csrfHash, UserID: user.ID, CreatedAt: now, ExpiresAt: expires,
	}); err != nil {
		return Issued{}, fmt.Errorf("auth: create session: %w", err)
	}
	return Issued{
		Token:     token,
		CSRFToken: csrf,
		Principal: Principal{
			UserID: user.ID, Email: user.Email, DisplayName: user.DisplayName, ExpiresAt: expires,
			tokenHash: tokenHash, csrfHash: csrfHash,
		},
	}, nil
}

// Authenticate resolves a session token. It returns ErrNoSession for
// malformed, unknown, revoked, expired or idle tokens.
func (s *Service) Authenticate(ctx context.Context, token string) (Principal, error) {
	hash, ok := hashToken(token)
	if !ok {
		return Principal{}, ErrNoSession
	}
	now := s.now().UTC()
	live, err := s.store.LiveSession(ctx, hash, now, now.Add(-s.policy.IdleTimeout))
	if err != nil {
		return Principal{}, err
	}
	if now.Sub(live.LastSeenAt) >= s.policy.TouchInterval {
		if err := s.store.TouchSession(ctx, hash, now); err != nil {
			return Principal{}, fmt.Errorf("auth: touch session: %w", err)
		}
	}
	return Principal{
		UserID: live.UserID, Email: live.Email, DisplayName: live.DisplayName, ExpiresAt: live.ExpiresAt,
		tokenHash: hash, csrfHash: live.CSRFHash,
	}, nil
}

// Reauthenticate checks the principal's password again (step-up) before a
// decision that must be signed by the person at the keyboard, not just by
// whoever holds an open session. It returns ErrInvalidCredentials for a
// wrong password or a disabled or changed account, after the same hashing
// work in every case.
func (s *Service) Reauthenticate(ctx context.Context, p Principal, password string) error {
	if len(password) > MaxPasswordLen || p.UserID == uuid.Nil {
		_, _ = VerifyPassword(s.dummy(), password)
		return ErrInvalidCredentials
	}
	user, err := s.store.UserByEmail(ctx, NormalizeEmail(p.Email))
	switch {
	case errors.Is(err, ErrInvalidCredentials):
		_, _ = VerifyPassword(s.dummy(), password)
		return ErrInvalidCredentials
	case err != nil:
		return err
	}
	ok, err := VerifyPassword(user.PasswordHash, password)
	if err != nil {
		return fmt.Errorf("auth: stored hash for user %s: %w", user.ID, err)
	}
	if !ok || user.Disabled || user.ID != p.UserID {
		return ErrInvalidCredentials
	}
	return nil
}

// Logout revokes the principal's session.
func (s *Service) Logout(ctx context.Context, p Principal) error {
	return s.store.RevokeSession(ctx, p.tokenHash, s.now().UTC())
}

// Memberships lists the organizations the principal belongs to.
func (s *Service) Memberships(ctx context.Context, p Principal) ([]Membership, error) {
	return s.store.Memberships(ctx, p.UserID)
}

// Membership returns the principal's roles in orgSlug or ErrNotMember.
func (s *Service) Membership(ctx context.Context, p Principal, orgSlug string) (Membership, error) {
	return s.store.Membership(ctx, p.UserID, orgSlug)
}

// CheckCSRF compares a header token with the session's CSRF digest in
// constant time.
func (p Principal) CheckCSRF(token string) bool {
	hash, ok := hashToken(token)
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare(hash[:], p.csrfHash[:]) == 1
}

// dummy returns a hash used to spend the same time on unknown emails as on
// wrong passwords.
func (s *Service) dummy() string {
	s.dummyOnce.Do(func() {
		h, err := HashPassword("coldtrace-dummy-password", s.params)
		if err == nil {
			s.dummyHash = h
		}
	})
	return s.dummyHash
}

// tokenBytes is the entropy of session and CSRF tokens.
const tokenBytes = 32

func newToken() (string, [32]byte, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", [32]byte{}, fmt.Errorf("auth: read token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), sha256.Sum256(b), nil
}

// hashToken decodes a token and returns the SHA-256 of its bytes. Anything
// that is not exactly tokenBytes of base64url is rejected before any lookup.
func hashToken(token string) ([32]byte, bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(tokenBytes) {
		return [32]byte{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != tokenBytes {
		return [32]byte{}, false
	}
	return sha256.Sum256(b), true
}
