// Package stock owns the movement ledger and the quantity projection.
package stock

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// ErrProductNotFound reports a movement for a product outside the tenant.
var ErrProductNotFound = errors.New("stock product not found")

// ErrZeroDelta reports a no-op movement.
var ErrZeroDelta = errors.New("stock movement delta must not be zero")

// Movement is one immutable stock change.
type Movement struct {
	ProductID     uuid.UUID
	Delta         int
	Reason        string
	ActorUserID   *uuid.UUID
	ActorDeviceID *uuid.UUID
	InvoiceID     *uuid.UUID
	ExternalRef   string
}

// Drift is a product whose projection disagrees with the ledger.
type Drift struct {
	ProductID uuid.UUID
	SKU       string
	Projected int
	Ledger    int64
}

// MovementSummary is one row of the stock movement list.
type MovementSummary struct {
	ID        uuid.UUID `json:"id"`
	SKU       string    `json:"sku"`
	Delta     int       `json:"delta"`
	Before    int       `json:"before"`
	After     int       `json:"after"`
	Reason    string    `json:"reason"`
	Status    string    `json:"status"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

// ListMovementsFilter selects a keyset page ordered by created_at and id.
type ListMovementsFilter struct {
	SKU    string
	From   time.Time
	To     time.Time
	Cursor string
	Limit  int
}

// ListMovementsResult is one page of movements.
type ListMovementsResult struct {
	Items      []MovementSummary
	NextCursor string
}

// Repository is the persistence port for the stock ledger.
type Repository interface {
	Apply(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, movement Movement) (before, after int, err error)
	Reconcile(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) ([]Drift, error)
	CountDrift(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) (int, error)
	ListMovements(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, filter ListMovementsFilter) (ListMovementsResult, error)
}
