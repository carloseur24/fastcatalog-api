package db

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// WithTenant runs fn inside a transaction whose session carries the tenant id.
// It delegates to the shared platform primitive so there is one implementation
// of the set_config boilerplate.
func WithTenant(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	return platformpg.WithTenant(ctx, pool, tenantID, func(_ context.Context, tx pgx.Tx) error {
		return fn(tx)
	})
}
