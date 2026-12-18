package jobs

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Handler executes one job type.
type Handler func(ctx context.Context, job Job) (any, error)

// workerConcurrency is the number of claim/execute loops per process.
const workerConcurrency = 4

// Worker claims and executes jobs.
type Worker struct {
	pool        *pgxpool.Pool
	logger      *slog.Logger
	id          string
	lease       time.Duration
	timeout     time.Duration
	concurrency int
	handlers    map[string]Handler
}

// NewWorker builds a worker with a stable id for lease ownership.
func NewWorker(pool *pgxpool.Pool, logger *slog.Logger) *Worker {
	if logger == nil {
		logger = slog.Default()
	}
	return &Worker{
		pool:        pool,
		logger:      logger,
		id:          "worker-" + uuid.NewString()[:8],
		lease:       5 * time.Minute,
		timeout:     10 * time.Minute,
		concurrency: workerConcurrency,
		handlers:    map[string]Handler{},
	}
}

// Register adds a handler for a job type.
func (w *Worker) Register(jobType string, handler Handler) {
	w.handlers[jobType] = handler
}

// Run processes jobs until the context is cancelled.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 0; i < w.concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.loop(ctx)
		}()
	}
	wg.Wait()
}

func (w *Worker) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		job, err := Claim(ctx, w.pool, w.id, w.lease)
		if err != nil {
			w.logger.Error("claim job", "error", err)
			sleep(ctx, 5*time.Second)
			continue
		}
		if job == nil {
			sleep(ctx, 2*time.Second)
			continue
		}

		w.execute(ctx, job)
	}
}

func (w *Worker) execute(ctx context.Context, job *Job) {
	handler, ok := w.handlers[job.Type]
	if !ok {
		_ = Fail(ctx, w.pool, job, job.LockedBy, errUnknownType(job.Type))
		w.logger.Warn("no handler for job", "type", job.Type, "id", job.ID)
		return
	}

	jobCtx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()

	started := time.Now()

	stopHeartbeat := make(chan struct{})
	go func() { //nolint:gosec // lease heartbeat intentionally detaches from a cancelled job context.
		ticker := time.NewTicker(w.lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-stopHeartbeat:
				return
			case <-ticker.C:
				// The heartbeat must outlive a cancelled job context so a
				// long-running handler can finish its cleanup.
				if err := Extend(context.Background(), w.pool, job.ID, job.LockedBy, w.lease); err != nil { //nolint:gosec // intentional detached heartbeat.
					w.logger.Warn("extend lease", "id", job.ID, "error", err)
				}
			}
		}
	}()
	defer close(stopHeartbeat)

	result, err := handler(jobCtx, *job)
	if err != nil {
		w.logger.Error("job failed", "type", job.Type, "id", job.ID, "error", err)
		_ = Fail(ctx, w.pool, job, job.LockedBy, err)
		return
	}

	if err := Complete(ctx, w.pool, job.ID, job.LockedBy, result); err != nil {
		w.logger.Error("complete job", "id", job.ID, "error", err)
	}
	w.logger.Info("job done", "type", job.Type, "id", job.ID, "duration_ms", time.Since(started).Milliseconds())
}

func sleep(ctx context.Context, duration time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(duration):
	}
}

type unknownTypeError string

func (e unknownTypeError) Error() string { return "no handler for job type " + string(e) }

func errUnknownType(jobType string) error { return unknownTypeError(jobType) }
