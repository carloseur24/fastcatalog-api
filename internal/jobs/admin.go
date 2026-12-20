package jobs

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// AdminService is the tenant-scoped admin API for the job queue.
type AdminService struct {
	db platformpg.DB
}

// NewAdminService builds the admin service around the application database.
func NewAdminService(db platformpg.DB) *AdminService { return &AdminService{db: db} }

// List reads a tenant-scoped job page.
func (s *AdminService) List(ctx context.Context, tenantID uuid.UUID, filter ListFilter) (ListResult, error) {
	return List(ctx, s.db, tenantID, filter)
}

// Get loads one tenant-scoped job.
func (s *AdminService) Get(ctx context.Context, tenantID, jobID uuid.UUID) (*Job, error) {
	return Get(ctx, s.db, tenantID, jobID)
}

// Enqueue inserts a job and its audit entry in one tenant transaction.
func (s *AdminService) Enqueue(ctx context.Context, tenantID uuid.UUID, jobType string, payload any, actor *uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := platformpg.WithTenant(ctx, s.db, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = Enqueue(ctx, tx, tenantID, jobType, payload)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID:    tenantID,
			ActorUserID: actor,
			Action:      "job.enqueue",
			Entity:      "job",
			EntityID:    &id,
			After:       map[string]any{"type": jobType},
		})
	})
	return id, err
}
