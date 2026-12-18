// Package jobs runs the Postgres-backed queue, the cron scheduler and the
// worker adapters that replaced the GitHub Actions runtime jobs.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/platform/keyset"
	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// Job is one queued unit of work.
type Job struct {
	ID          uuid.UUID       `json:"id"`
	TenantID    uuid.UUID       `json:"tenant_id"`
	Type        string          `json:"type"`
	Payload     json.RawMessage `json:"payload"`
	Attempts    int             `json:"attempts"`
	MaxAttempts int             `json:"max_attempts"`
	RunAfter    time.Time       `json:"run_after"`
	Status      string          `json:"status"`
	LockedBy    string          `json:"-"`
	LastError   string          `json:"last_error,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
}

// Enqueue adds a job.
func Enqueue(ctx context.Context, exec platformpg.Executor, tenantID uuid.UUID, jobType string, payload any) (uuid.UUID, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return uuid.Nil, fmt.Errorf("encode payload: %w", err)
	}

	id := uuid.New()
	if _, err := exec.Exec(ctx, `
		INSERT INTO jobs (id, tenant_id, type, payload)
		VALUES ($1, $2, $3, $4)`, id, tenantID, jobType, raw); err != nil {
		return uuid.Nil, fmt.Errorf("enqueue %s: %w", jobType, err)
	}
	return id, nil
}

// Claim leases the next runnable job.
func Claim(ctx context.Context, exec platformpg.Executor, workerID string, lease time.Duration) (*Job, error) {
	var job Job
	err := exec.QueryRow(ctx, `
		UPDATE jobs
		   SET status = 'running', attempts = attempts + 1,
		       locked_by = $1, lease_until = now() + $2, updated_at = now()
		 WHERE id = (
			SELECT id FROM jobs
			 WHERE (status = 'queued' AND run_after <= now())
			    OR (status = 'running' AND lease_until IS NOT NULL AND lease_until < now())
			 ORDER BY run_after
			 FOR UPDATE SKIP LOCKED
			 LIMIT 1
		 )
		RETURNING id, tenant_id, type, payload, attempts, max_attempts, run_after, status, created_at, locked_by`,
		workerID, lease).Scan(
		&job.ID, &job.TenantID, &job.Type, &job.Payload, &job.Attempts,
		&job.MaxAttempts, &job.RunAfter, &job.Status, &job.CreatedAt, &job.LockedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim job: %w", err)
	}
	return &job, nil
}

var errLeaseLost = errors.New("job lease is no longer owned by this worker")

// Extend renews the lease of a running job owned by workerID.
func Extend(ctx context.Context, pool *pgxpool.Pool, jobID uuid.UUID, workerID string, lease time.Duration) error {
	tag, err := pool.Exec(ctx, `
		UPDATE jobs SET lease_until = now() + $3, updated_at = now()
		 WHERE id = $1 AND locked_by = $2 AND status = 'running'`, jobID, workerID, lease)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errLeaseLost
	}
	return nil
}

// Complete marks a job done only while workerID still owns the lease.
func Complete(ctx context.Context, pool *pgxpool.Pool, jobID uuid.UUID, workerID string, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	tag, err := pool.Exec(ctx, `
		UPDATE jobs SET status = 'done', result = $3, last_error = NULL,
		       locked_by = NULL, lease_until = NULL, updated_at = now()
		 WHERE id = $1 AND locked_by = $2 AND status = 'running'`, jobID, workerID, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errLeaseLost
	}
	return nil
}

// Fail retries with exponential backoff or moves the job to dead only while
// workerID still owns the lease.
func Fail(ctx context.Context, pool *pgxpool.Pool, job *Job, workerID string, cause error) error {
	message := "unknown error"
	if cause != nil {
		message = cause.Error()
	}

	var (
		tag pgconn.CommandTag
		err error
	)
	if job.Attempts >= job.MaxAttempts {
		tag, err = pool.Exec(ctx, `
			UPDATE jobs SET status = 'dead', last_error = $3, locked_by = NULL,
			       lease_until = NULL, updated_at = now()
			 WHERE id = $1 AND locked_by = $2 AND status = 'running'`,
			job.ID, workerID, message)
	} else {
		backoff := time.Minute << (job.Attempts - 1)
		if backoff > time.Hour {
			backoff = time.Hour
		}
		tag, err = pool.Exec(ctx, `
			UPDATE jobs SET status = 'queued', run_after = now() + $4,
			       last_error = $3, locked_by = NULL, lease_until = NULL, updated_at = now()
			 WHERE id = $1 AND locked_by = $2 AND status = 'running'`,
			job.ID, workerID, message, backoff)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errLeaseLost
	}
	return nil
}

// Get loads one job for the admin API.
func Get(ctx context.Context, exec platformpg.Executor, tenantID, jobID uuid.UUID) (*Job, error) {
	var job Job
	err := exec.QueryRow(ctx, `
		SELECT id, tenant_id, type, payload, attempts, max_attempts, run_after,
		       status, COALESCE(last_error, ''), result, created_at
		  FROM jobs WHERE tenant_id = $1 AND id = $2`, tenantID, jobID).Scan(
		&job.ID, &job.TenantID, &job.Type, &job.Payload, &job.Attempts, &job.MaxAttempts,
		&job.RunAfter, &job.Status, &job.LastError, &job.Result, &job.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &job, err
}

// List returns recent jobs.
// ListFilter selects a keyset page ordered by created_at and id.
type ListFilter struct {
	Status string
	Type   string
	Cursor string
	Limit  int
}

// ListResult is one page of jobs.
type ListResult struct {
	Items      []Job
	NextCursor string
}

// List reads a tenant-scoped job page.
func List(ctx context.Context, exec platformpg.Executor, tenantID uuid.UUID, filter ListFilter) (ListResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	createdAt, id, hasCursor := decodeCursor(filter.Cursor)
	rows, err := exec.Query(ctx, `
		SELECT id, tenant_id, type, payload, attempts, max_attempts, run_after,
		       status, COALESCE(last_error, ''), result, created_at
		  FROM jobs
		 WHERE tenant_id = $1
		   AND ($2 = '' OR status = $2)
		   AND ($3 = '' OR type = $3)
		   AND ($4::timestamptz IS NULL OR (created_at, id) < ($4, $5::uuid))
		 ORDER BY created_at DESC, id DESC
		 LIMIT $6`, tenantID, filter.Status, filter.Type,
		nullableTime(createdAt, hasCursor), nullableUUID(id, hasCursor), filter.Limit+1)
	if err != nil {
		return ListResult{}, err
	}
	defer rows.Close()

	result := ListResult{Items: []Job{}}
	for rows.Next() {
		var job Job
		if err := rows.Scan(&job.ID, &job.TenantID, &job.Type, &job.Payload, &job.Attempts,
			&job.MaxAttempts, &job.RunAfter, &job.Status, &job.LastError, &job.Result, &job.CreatedAt); err != nil {
			return ListResult{}, err
		}
		result.Items = append(result.Items, job)
	}
	if err := rows.Err(); err != nil {
		return ListResult{}, err
	}
	if len(result.Items) > filter.Limit {
		result.Items = result.Items[:filter.Limit]
		last := result.Items[len(result.Items)-1]
		result.NextCursor = keyset.Encode(last.CreatedAt.UTC().Format(time.RFC3339Nano), last.ID.String())
	}
	return result, nil
}

func decodeCursor(raw string) (time.Time, uuid.UUID, bool) {
	values, ok := keyset.Decode(raw)
	if !ok || len(values) != 2 {
		return time.Time{}, uuid.Nil, false
	}
	at, err := time.Parse(time.RFC3339Nano, values[0])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	id, err := uuid.Parse(values[1])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	return at, id, true
}

func nullableTime(at time.Time, ok bool) any {
	if !ok {
		return nil
	}
	return at
}

func nullableUUID(id uuid.UUID, ok bool) any {
	if !ok {
		return nil
	}
	return id
}
