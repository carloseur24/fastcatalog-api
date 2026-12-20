// Package ops composes operational read models from the source and stock
// contexts.
package ops

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
)

// SyncRun is one import run summary.
type SyncRun struct {
	ID             uuid.UUID  `json:"id"`
	Status         string     `json:"status"`
	RowsSeen       int        `json:"rows_seen"`
	RowsCreated    int        `json:"rows_created"`
	RowsUpdated    int        `json:"rows_updated"`
	RowsMissing    int        `json:"rows_missing"`
	RowsFailed     int        `json:"rows_failed"`
	BreakerTripped bool       `json:"breaker_tripped"`
	StartedAt      time.Time  `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// SyncStatus is the operational sync dashboard.
type SyncStatus struct {
	Runs       []SyncRun `json:"runs"`
	StockDrift int       `json:"stock_drift"`
}

// Service is the operations application boundary.
type Service struct {
	exec pg.Executor
}

// NewService builds the operations service.
func NewService(exec pg.Executor) *Service { return &Service{exec: exec} }

// Status reads the last imports and the current stock drift.
func (s *Service) Status(ctx context.Context, tenantID uuid.UUID, stockSvc *stock.Service) (SyncStatus, error) {
	return Status(ctx, s.exec, tenantID, stockSvc)
}

// Status reads the last imports and the current stock drift.
func Status(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, stockSvc *stock.Service) (SyncStatus, error) {
	rows, err := exec.Query(ctx, `
		SELECT id, status, rows_seen, rows_created, rows_updated, rows_missing,
		       rows_failed, breaker_tripped, started_at, finished_at
		  FROM sync_runs WHERE tenant_id = $1
		 ORDER BY started_at DESC LIMIT 10`, tenantID)
	if err != nil {
		return SyncStatus{}, err
	}
	defer rows.Close()

	status := SyncStatus{Runs: []SyncRun{}}
	for rows.Next() {
		var run SyncRun
		if err := rows.Scan(&run.ID, &run.Status, &run.RowsSeen, &run.RowsCreated,
			&run.RowsUpdated, &run.RowsMissing, &run.RowsFailed, &run.BreakerTripped,
			&run.StartedAt, &run.FinishedAt); err != nil {
			return SyncStatus{}, err
		}
		status.Runs = append(status.Runs, run)
	}
	if err := rows.Err(); err != nil {
		return SyncStatus{}, err
	}
	status.StockDrift, err = stockSvc.CountDrift(ctx, exec, tenantID)
	if err != nil {
		return SyncStatus{}, err
	}
	return status, nil
}
