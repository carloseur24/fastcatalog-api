package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

const tenantID = "00000000-0000-0000-0000-000000000001"

func setup(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.DSN(t)

	ctx := context.Background()
	if err := db.MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	tenant := uuid.MustParse(tenantID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestQueueLifecycle(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	id, err := Enqueue(ctx, pool, tenant, "test.job", map[string]string{"hello": "world"})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	job, err := Claim(ctx, pool, "worker-1", time.Minute)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if job == nil || job.ID != id || job.Type != "test.job" || job.Attempts != 1 {
		t.Fatalf("claimed = %+v", job)
	}

	if err := Complete(ctx, pool, job.ID, job.LockedBy, map[string]string{"status": "ok"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	stored, err := Get(ctx, pool, tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "done" {
		t.Fatalf("status = %q, want done", stored.Status)
	}

	next, err := Claim(ctx, pool, "worker-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if next != nil {
		t.Fatalf("claimed a second job: %+v", next)
	}
}

func TestFailMovesToDeadAfterMaxAttempts(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	id, err := Enqueue(ctx, pool, tenant, "test.job", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE jobs SET max_attempts = 1 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	job, err := Claim(ctx, pool, "worker-1", time.Minute)
	if err != nil || job == nil {
		t.Fatalf("Claim: %v %v", job, err)
	}
	if err := Fail(ctx, pool, job, job.LockedBy, errors.New("boom")); err != nil {
		t.Fatalf("Fail: %v", err)
	}

	stored, err := Get(ctx, pool, tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "dead" || stored.LastError != "boom" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestFailRetriesWithBackoff(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	id, err := Enqueue(ctx, pool, tenant, "test.job", nil)
	if err != nil {
		t.Fatal(err)
	}

	job, err := Claim(ctx, pool, "worker-1", time.Minute)
	if err != nil || job == nil {
		t.Fatalf("Claim: %v %v", job, err)
	}
	if err := Fail(ctx, pool, job, job.LockedBy, errors.New("temporary")); err != nil {
		t.Fatal(err)
	}

	stored, err := Get(ctx, pool, tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "queued" {
		t.Fatalf("status = %q, want queued", stored.Status)
	}
	if !stored.RunAfter.After(time.Now()) {
		t.Fatalf("run_after = %v, want a future time", stored.RunAfter)
	}
}

func TestClaimReclaimsExpiredLeaseAndRejectsStaleOwner(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	id, err := Enqueue(ctx, pool, tenant, "test.job", nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := Claim(ctx, pool, "worker-1", time.Minute)
	if err != nil || first == nil {
		t.Fatalf("first claim: %v %v", first, err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE jobs SET lease_until = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	second, err := Claim(ctx, pool, "worker-2", time.Minute)
	if err != nil || second == nil || second.ID != id {
		t.Fatalf("reclaim = %+v, %v", second, err)
	}
	if err := Complete(ctx, pool, id, "worker-1", map[string]string{}); !errors.Is(err, errLeaseLost) {
		t.Fatalf("stale Complete = %v, want errLeaseLost", err)
	}
	if err := Complete(ctx, pool, id, "worker-2", map[string]string{}); err != nil {
		t.Fatalf("new owner Complete: %v", err)
	}
}

func TestSchedulerInitialisesThenFires(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	if _, err := pool.Exec(ctx, `
		INSERT INTO job_schedules (id, tenant_id, name, cron, timezone, job_type)
		VALUES ($1, $2, 'test-schedule', '* * * * *', 'UTC', 'test.job')`,
		uuid.New(), tenant); err != nil {
		t.Fatal(err)
	}

	scheduler := NewScheduler(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if err := scheduler.tick(ctx); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	if count := countJobs(t, pool); count != 0 {
		t.Fatalf("first tick enqueued %d jobs, want 0", count)
	}

	if _, err := pool.Exec(ctx, `
		UPDATE job_schedules SET next_run_at = now() - interval '1 minute'
		 WHERE tenant_id = $1 AND name = 'test-schedule'`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.tick(ctx); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if count := countJobs(t, pool); count != 1 {
		t.Fatalf("second tick enqueued %d jobs, want 1", count)
	}
}

func countJobs(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM jobs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
