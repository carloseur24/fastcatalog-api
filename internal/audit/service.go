package audit

import (
	"context"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// Service is the audit application boundary over a persistence executor.
type Service struct {
	exec pg.Executor
}

// NewService builds the audit service.
func NewService(exec pg.Executor) *Service { return &Service{exec: exec} }

// List reads a tenant-scoped audit page.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, filter ListFilter) (ListResult, error) {
	return List(ctx, s.exec, tenantID, filter)
}
