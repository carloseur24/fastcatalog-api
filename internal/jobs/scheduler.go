package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"
)

// Scheduler turns job_schedules rows into queued jobs.
type Scheduler struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

// NewScheduler builds a scheduler.
func NewScheduler(pool *pgxpool.Pool, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{pool: pool, logger: logger}
}

// Run ticks every 30 seconds until the context is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		if err := s.tick(ctx); err != nil {
			s.logger.Error("scheduler tick", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type schedule struct {
	ID       string
	TenantID string
	Name     string
	Cron     string
	Timezone string
	JobType  string
	Payload  []byte
	NextRun  *time.Time
}

func (s *Scheduler) tick(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT id::text, tenant_id::text, name, cron, timezone, job_type, payload, next_run_at
		  FROM job_schedules
		 WHERE enabled
		   AND (next_run_at IS NULL OR next_run_at <= now())
		 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return err
	}

	var due []schedule
	for rows.Next() {
		var item schedule
		if err := rows.Scan(&item.ID, &item.TenantID, &item.Name, &item.Cron,
			&item.Timezone, &item.JobType, &item.Payload, &item.NextRun); err != nil {
			rows.Close()
			return err
		}
		due = append(due, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, item := range due {
		next, err := nextRun(item.Cron, item.Timezone, time.Now())
		if err != nil {
			s.logger.Error("invalid schedule", "name", item.Name, "cron", item.Cron, "error", err)
			continue
		}

		// A schedule with no previous run is initialised, not fired: this avoids
		// a burst of every cron at first boot.
		if item.NextRun != nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO jobs (id, tenant_id, type, payload)
				SELECT gen_random_uuid(), $1, $2, $3
				 WHERE EXISTS (SELECT 1 FROM tenants WHERE id = $1)`,
				item.TenantID, item.JobType, item.Payload); err != nil {
				return err
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE job_schedules SET last_run_at = now(), next_run_at = $2
			 WHERE id = $1`, item.ID, next); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func nextRun(expression, timezone string, from time.Time) (time.Time, error) {
	location, err := time.LoadLocation(timezone)
	if err != nil {
		location = time.UTC
	}
	spec, err := cron.ParseStandard(expression)
	if err != nil {
		return time.Time{}, err
	}
	return spec.Next(from.In(location)), nil
}
