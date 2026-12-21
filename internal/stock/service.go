package stock

import (
	"context"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// Service is the stock application service.
type Service struct {
	repo Repository
}

// NewService builds the stock service.
func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

// Apply records a movement through the repository inside the caller's
// transaction.
func (s *Service) Apply(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, movement Movement) (before, after int, err error) {
	return s.repo.Apply(ctx, exec, tenantID, movement)
}

// Reconcile returns every product whose projection disagrees with the ledger.
func (s *Service) Reconcile(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) ([]Drift, error) {
	return s.repo.Reconcile(ctx, exec, tenantID)
}

// CountDrift returns how many products disagree with the ledger.
func (s *Service) CountDrift(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) (int, error) {
	return s.repo.CountDrift(ctx, exec, tenantID)
}

// ListMovements reads a keyset page of movements.
func (s *Service) ListMovements(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, filter ListMovementsFilter) (ListMovementsResult, error) {
	return s.repo.ListMovements(ctx, exec, tenantID, filter)
}

// Adjust applies one manual movement in its own tenant transaction and audits
// the before/after quantities.
func (s *Service) Adjust(ctx context.Context, db pg.DB, tenantID, productID uuid.UUID, delta int, reason string, actor *uuid.UUID) (before, after int, err error) {
	if delta == 0 {
		return 0, 0, ErrZeroDelta
	}
	err = pg.WithTenant(ctx, db, tenantID, func(ctx context.Context, tx pg.Tx) error {
		var err error
		before, after, err = s.repo.Apply(ctx, tx, tenantID, Movement{
			ProductID:   productID,
			Delta:       delta,
			Reason:      reason,
			ActorUserID: actor,
		})
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actor, Action: "stock.adjust",
			Entity: "product", EntityID: &productID,
			Before: map[string]int{"quantity": before}, After: map[string]int{"quantity": after},
		})
	})
	return before, after, err
}
