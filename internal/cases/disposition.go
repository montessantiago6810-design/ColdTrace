package cases

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Decision is the QA disposition of the product a case is about.
type Decision string

// Decisions. Release: the product may be used. Quarantine: it is held
// until further testing or a stability assessment. Reject: it must not be
// used.
const (
	DecisionRelease    Decision = "release"
	DecisionQuarantine Decision = "quarantine"
	DecisionReject     Decision = "reject"
)

// Decisions lists the decisions in a stable order.
var Decisions = []Decision{DecisionRelease, DecisionQuarantine, DecisionReject}

// DispositionRecordFormat names the layout of the bytes a disposition's
// RecordSHA256 is computed over.
const DispositionRecordFormat = "coldtrace-disposition/1"

// MaxRationale bounds the reviewer's written rationale.
const MaxRationale = 2000

// StepUpMaxAge is the longest a re-authentication may precede the
// decision it signs (the database checks the same bound).
const StepUpMaxAge = 5 * time.Minute

// Errors of dispositions.
var (
	// ErrNoDisposition means the case has no disposition yet.
	ErrNoDisposition = errors.New("cases: no disposition")
	// ErrDispositionExists means the case already has its one disposition.
	ErrDispositionExists = errors.New("cases: case already has a disposition")
	// ErrSnapshotMismatch means the reviewer decided on another snapshot
	// than the one stored with the case.
	ErrSnapshotMismatch = errors.New("cases: decision names another snapshot")
	// ErrSnapshotUnverified means the stored snapshot fails its hash check,
	// so nothing may be decided on it.
	ErrSnapshotUnverified = errors.New("cases: snapshot does not match its hash")
	// ErrStepUpFailed means the re-authentication was refused.
	ErrStepUpFailed = errors.New("cases: re-authentication failed")
)

// Disposition is a recorded QA decision. Rows are never changed or
// deleted; RecordSHA256 covers every field, so a copy can be checked later.
type Disposition struct {
	ID                uuid.UUID
	OrgID             uuid.UUID
	CaseID            uuid.UUID
	Decision          Decision
	Rationale         string
	SnapshotSHA256    string
	ReauthenticatedAt time.Time
	DecidedBy         uuid.UUID
	DecidedByName     string
	DecidedAt         time.Time
	RecordSHA256      string
}

// RecordBytes is the canonical text the record hash covers: one field per
// line, times in UTC with nanoseconds, the rationale last (it may contain
// newlines).
func (d Disposition) RecordBytes() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nid:%s\norg:%s\ncase:%s\nsnapshot:%s\ndecision:%s\ndecidedBy:%s\ndecidedAt:%s\nreauthenticatedAt:%s\nrationale:%s",
		DispositionRecordFormat, d.ID, d.OrgID, d.CaseID, d.SnapshotSHA256, d.Decision, d.DecidedBy,
		d.DecidedAt.UTC().Format(time.RFC3339Nano), d.ReauthenticatedAt.UTC().Format(time.RFC3339Nano), d.Rationale)
	return []byte(b.String())
}

// Intact reports whether RecordSHA256 still matches the fields.
func (d Disposition) Intact() bool { return Digest(d.RecordBytes()) == d.RecordSHA256 }

// NewDisposition is the input to Service.Dispose. SnapshotSHA256 is the
// hash the reviewer saw on screen; it must be the case's.
type NewDisposition struct {
	Decision       Decision
	Rationale      string
	SnapshotSHA256 string
}

// DispositionStore persists dispositions.
type DispositionStore interface {
	// InsertDisposition stores d; ErrDispositionExists when the case has
	// one already (also under concurrent inserts).
	InsertDisposition(ctx context.Context, d Disposition) (Disposition, error)
	// Disposition returns the case's disposition or ErrNoDisposition.
	Disposition(ctx context.Context, orgID, caseID uuid.UUID) (Disposition, error)
}

// StepUp re-authenticates the person deciding; any error refuses the
// decision.
type StepUp func(ctx context.Context) error

// WithDispositions enables dispositions on the service.
func (s *Service) WithDispositions(ds DispositionStore) *Service {
	s.dispositions = ds
	return s
}

// ErrDispositionsDisabled means the service has no DispositionStore.
var ErrDispositionsDisabled = errors.New("cases: dispositions are not configured")

// Dispose records the QA decision for a case. Order matters: the input is
// validated, the case is loaded and its snapshot verified and compared
// with the one the reviewer saw, and only then is stepUp called, so a
// password is never checked for a request that would be refused anyway.
func (s *Service) Dispose(ctx context.Context, orgID, by, caseID uuid.UUID, in NewDisposition, stepUp StepUp) (Disposition, error) {
	if s.dispositions == nil {
		return Disposition{}, ErrDispositionsDisabled
	}
	fields := map[string]string{}
	if !validDecision(in.Decision) {
		fields["decision"] = "must be release, quarantine or reject"
	}
	rationale := strings.TrimSpace(in.Rationale)
	switch {
	case rationale == "":
		fields["rationale"] = "is required"
	case utf8.RuneCountInString(rationale) > MaxRationale:
		fields["rationale"] = fmt.Sprintf("must be at most %d characters", MaxRationale)
	case hasControl(rationale, true):
		fields["rationale"] = "must not contain control characters"
	}
	if !isHexDigest(in.SnapshotSHA256) {
		fields["snapshotSha256"] = "must be the case's snapshot SHA-256"
	}
	if len(fields) > 0 {
		return Disposition{}, &ValidationError{Fields: fields}
	}

	d, err := s.Get(ctx, orgID, caseID)
	if err != nil {
		return Disposition{}, err
	}
	if !d.Verified {
		return Disposition{}, ErrSnapshotUnverified
	}
	if d.SnapshotSHA256 != in.SnapshotSHA256 {
		return Disposition{}, ErrSnapshotMismatch
	}
	if _, err := s.dispositions.Disposition(ctx, orgID, caseID); err == nil {
		return Disposition{}, ErrDispositionExists
	} else if !errors.Is(err, ErrNoDisposition) {
		return Disposition{}, err
	}

	if err := stepUp(ctx); err != nil {
		return Disposition{}, fmt.Errorf("%w: %w", ErrStepUpFailed, err)
	}
	reauthAt := s.now().UTC().Truncate(time.Microsecond)
	rec := Disposition{
		ID: uuid.New(), OrgID: orgID, CaseID: caseID, Decision: in.Decision, Rationale: rationale,
		SnapshotSHA256: d.SnapshotSHA256, ReauthenticatedAt: reauthAt, DecidedBy: by,
		DecidedAt: s.now().UTC().Truncate(time.Microsecond),
	}
	if rec.DecidedAt.Before(reauthAt) {
		rec.DecidedAt = reauthAt
	}
	rec.RecordSHA256 = Digest(rec.RecordBytes())
	return s.dispositions.InsertDisposition(ctx, rec)
}

// Disposition returns the case's disposition (ErrNoDisposition when none).
// The case must exist in the organization.
func (s *Service) Disposition(ctx context.Context, orgID, caseID uuid.UUID) (Disposition, error) {
	if s.dispositions == nil {
		return Disposition{}, ErrDispositionsDisabled
	}
	if _, err := s.store.Get(ctx, orgID, caseID); err != nil {
		return Disposition{}, err
	}
	return s.dispositions.Disposition(ctx, orgID, caseID)
}

func validDecision(d Decision) bool {
	for _, x := range Decisions {
		if d == x {
			return true
		}
	}
	return false
}

func isHexDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
