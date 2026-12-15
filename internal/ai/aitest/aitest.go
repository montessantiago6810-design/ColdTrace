// Package aitest provides an in-memory ai.DraftStore and scripted
// summarizers for tests.
package aitest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
)

// Store keeps drafts in memory with the same rules as store.DraftStore.
type Store struct {
	mu     sync.Mutex
	drafts []ai.Draft
	names  map[uuid.UUID]string
}

// NewStore returns an empty store.
func NewStore() *Store { return &Store{names: map[uuid.UUID]string{}} }

// SetName sets the display name returned for a user.
func (s *Store) SetName(user uuid.UUID, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names[user] = name
}

func (s *Store) named(d ai.Draft) ai.Draft {
	d.CreatedByName = s.names[d.CreatedBy]
	if d.DecidedBy != nil {
		d.DecidedByName = s.names[*d.DecidedBy]
	}
	return d
}

// Insert implements ai.DraftStore.
func (s *Store) Insert(_ context.Context, d ai.Draft) (ai.Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drafts = append(s.drafts, d)
	return s.named(d), nil
}

// List implements ai.DraftStore.
func (s *Store) List(_ context.Context, orgID, caseID uuid.UUID) ([]ai.Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []ai.Draft{}
	for i := len(s.drafts) - 1; i >= 0; i-- {
		if d := s.drafts[i]; d.OrgID == orgID && d.CaseID == caseID {
			out = append(out, s.named(d))
		}
	}
	return out, nil
}

// Get implements ai.DraftStore.
func (s *Store) Get(_ context.Context, orgID, caseID, id uuid.UUID) (ai.Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.drafts {
		if d.ID == id && d.OrgID == orgID && d.CaseID == caseID {
			return s.named(d), nil
		}
	}
	return ai.Draft{}, ai.ErrDraftNotFound
}

// Decide implements ai.DraftStore.
func (s *Store) Decide(_ context.Context, orgID, caseID, id uuid.UUID, status string, by uuid.UUID, at time.Time) (ai.Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.drafts {
		if d.ID != id || d.OrgID != orgID || d.CaseID != caseID {
			continue
		}
		if d.Status != ai.StatusDraft {
			return ai.Draft{}, ai.ErrNotReviewable
		}
		d.Status, d.DecidedBy, d.DecidedAt = status, &by, &at
		s.drafts[i] = d
		return s.named(d), nil
	}
	return ai.Draft{}, ai.ErrDraftNotFound
}

// CountSince implements ai.DraftStore.
func (s *Store) CountSince(_ context.Context, orgID uuid.UUID, t time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, d := range s.drafts {
		if d.OrgID == orgID && !d.CreatedAt.Before(t) {
			n++
		}
	}
	return n, nil
}

// Count returns every stored draft.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.drafts)
}

// Scripted answers with fixed content, or fails with Err.
type Scripted struct {
	mu      sync.Mutex
	Content []byte
	Err     error
	// Requests records what the model was sent.
	Requests []ai.Request
}

// Provider implements ai.Summarizer.
func (*Scripted) Provider() string { return "local" }

// Summarize implements ai.Summarizer.
func (m *Scripted) Summarize(_ context.Context, req ai.Request) (ai.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Requests = append(m.Requests, req)
	if m.Err != nil {
		return ai.Response{}, m.Err
	}
	return ai.Response{Content: slices.Clone(m.Content), Model: "scripted-1", PromptTokens: 10, CompletionTokens: 5}, nil
}
