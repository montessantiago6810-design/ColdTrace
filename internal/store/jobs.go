package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/jobs"
)

// JobStore implements jobs.Store on PostgreSQL (migration 00010).
type JobStore struct {
	pool *pgxpool.Pool
}

// NewJobStore returns a store backed by pool.
func NewJobStore(pool *pgxpool.Pool) *JobStore { return &JobStore{pool: pool} }

var _ jobs.Store = (*JobStore)(nil)

// Claim implements jobs.Store.
func (s *JobStore) Claim(ctx context.Context, req jobs.ClaimRequest) ([]jobs.Job, error) {
	if req.Limit <= 0 || len(req.Kinds) == 0 {
		return nil, nil
	}
	var out []jobs.Job
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A worker died on the job's last attempt: nothing is left to
		// retry, so it is dead rather than claimed once more.
		if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'dead', lease_owner = NULL, lease_until = NULL,
				last_error = 'lease expired during the last attempt (worker stopped or timed out)',
				finished_at = $2, updated_at = $2
			WHERE id IN (
				SELECT id FROM jobs WHERE status = 'running' AND kind = ANY($1) AND lease_until < $2 AND attempts >= max_attempts
				ORDER BY id FOR UPDATE SKIP LOCKED)`, req.Kinds, req.Now); err != nil {
			return fmt.Errorf("expire leases: %w", err)
		}
		rows, err := tx.Query(ctx, `WITH picked AS (
				SELECT id FROM jobs
				WHERE kind = ANY($1) AND (
					(status = 'queued' AND run_after <= $2)
					OR (status = 'running' AND lease_until < $2 AND attempts < max_attempts))
				ORDER BY run_after, id
				LIMIT $3
				FOR UPDATE SKIP LOCKED)
			UPDATE jobs j SET status = 'running', attempts = j.attempts + 1, lease_owner = $4,
				lease_until = $2::timestamptz + make_interval(secs => $5), updated_at = $2
			FROM picked WHERE j.id = picked.id
			RETURNING j.id, j.org_id, j.kind, j.payload, j.attempts, j.max_attempts, j.created_at, j.run_after`,
			req.Kinds, req.Now, req.Limit, req.Owner, req.Lease.Seconds())
		if err != nil {
			return fmt.Errorf("claim: %w", err)
		}
		type claimed struct {
			job      jobs.Job
			runAfter time.Time
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (claimed, error) {
			var c claimed
			err := row.Scan(&c.job.ID, &c.job.OrgID, &c.job.Kind, &c.job.Payload, &c.job.Attempt, &c.job.MaxAttempts,
				&c.job.CreatedAt, &c.runAfter)
			c.job.CreatedAt = c.job.CreatedAt.UTC()
			return c, err
		})
		if err != nil {
			return fmt.Errorf("claim: %w", err)
		}
		// UPDATE … RETURNING has no order; keep the claim order.
		slices.SortFunc(got, func(a, b claimed) int {
			if c := a.runAfter.Compare(b.runAfter); c != 0 {
				return c
			}
			return cmp.Compare(a.job.ID, b.job.ID)
		})
		out = make([]jobs.Job, len(got))
		for i, c := range got {
			out[i] = c.job
		}
		return nil
	})
	return out, err
}

// Succeed implements jobs.Store.
func (s *JobStore) Succeed(ctx context.Context, id int64, owner string, now time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'succeeded', lease_owner = NULL, lease_until = NULL,
			finished_at = $3, updated_at = $3
		WHERE id = $1 AND status = 'running' AND lease_owner = $2`, id, owner, now)
	if err != nil {
		return fmt.Errorf("succeed job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// Fail implements jobs.Store.
func (s *JobStore) Fail(ctx context.Context, id int64, owner string, now time.Time, retryAt *time.Time, reason string) error {
	status, finished, runAfter := "queued", (*time.Time)(nil), now
	if retryAt == nil {
		status, finished = "dead", &now
	} else {
		runAfter = *retryAt
	}
	tag, err := s.pool.Exec(ctx, `UPDATE jobs SET status = $3, lease_owner = NULL, lease_until = NULL,
			run_after = $4, last_error = $5, finished_at = $6, updated_at = $7
		WHERE id = $1 AND status = 'running' AND lease_owner = $2`, id, owner, status, runAfter, reason, finished, now)
	if err != nil {
		return fmt.Errorf("fail job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return jobs.ErrLeaseLost
	}
	return nil
}

// Requeue gives a dead job of the organization at least extra more
// attempts (never fewer than it had left), due now. It returns
// jobs.ErrNotFound for another organization's job, jobs.ErrNotDead when
// the job is not dead (a second click is harmless) and
// jobs.ErrNoAttemptsLeft when it already used the most attempts a job may
// have.
func (s *JobStore) Requeue(ctx context.Context, orgID uuid.UUID, id int64, extra int, now time.Time) error {
	if extra < 1 {
		extra = 1
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var status string
		var attempts int
		err := tx.QueryRow(ctx, `SELECT status, attempts FROM jobs WHERE org_id = $1 AND id = $2 FOR UPDATE`, orgID, id).Scan(&status, &attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return jobs.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("requeue job: %w", err)
		}
		if status != string(jobs.StatusDead) {
			return jobs.ErrNotDead
		}
		if attempts >= jobs.MaxAttempts {
			return jobs.ErrNoAttemptsLeft
		}
		_, err = tx.Exec(ctx, `UPDATE jobs SET status = 'queued', max_attempts = LEAST(GREATEST(max_attempts, attempts + $3), 100),
				run_after = $4, finished_at = NULL, updated_at = $4
			WHERE id = $1 AND org_id = $2`, id, orgID, extra, now)
		if err != nil {
			return fmt.Errorf("requeue job: %w", err)
		}
		return nil
	})
}

// QueueOutbox moves up to limit unpublished outbox events (oldest first,
// skipping rows another relay holds) into one job of kind each, with
// maxAttempts attempts, and marks them published — in one transaction, so
// an event becomes exactly one job. It returns the number of events moved.
func (s *JobStore) QueueOutbox(ctx context.Context, kind string, limit, maxAttempts int, now time.Time) (int, error) {
	var n int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `WITH pending AS (
				SELECT id FROM outbox_events WHERE published_at IS NULL
				ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED
			), published AS (
				UPDATE outbox_events e SET published_at = $4
				FROM pending WHERE e.id = pending.id
				RETURNING e.id, e.org_id, e.type, e.aggregate_type, e.aggregate_id, e.payload, e.created_at
			), queued AS (
				INSERT INTO jobs (org_id, kind, dedupe_key, payload, max_attempts, run_after, created_at, updated_at)
				SELECT org_id, $1, 'outbox:' || id,
					jsonb_build_object('eventId', id, 'type', type, 'aggregateType', aggregate_type,
						'aggregateId', aggregate_id, 'payload', payload, 'createdAt', created_at),
					$3, $4, $4, $4
				FROM published ORDER BY id
				ON CONFLICT (kind, dedupe_key) DO NOTHING
				RETURNING 1
			)
			SELECT count(*) FROM published`, kind, limit, maxAttempts, now).Scan(&n)
	})
	if err != nil {
		return 0, fmt.Errorf("queue outbox: %w", err)
	}
	return n, nil
}
