// Package pg holds the PostgreSQL primitives shared by every context:
// the pool/transaction executor abstraction, tenant-scoped transactions and
// nullable-value helpers.
package pg

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Executor is the query surface shared by *pgxpool.Pool and pgx.Tx. Repository
// functions accept an Executor so the same code runs on a pool or inside a
// caller-owned transaction.
type Executor interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Beginner starts a transaction.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Tx is the transaction type exposed by the platform so domain services do
// not need to import the driver directly.
type Tx = pgx.Tx

// DB is the pool surface used by application services: queries plus the
// ability to open a tenant transaction.
type DB interface {
	Executor
	Beginner
}

// WithTenant runs fn in a transaction whose session carries app.tenant_id.
// The transaction commits only when fn returns nil.
func WithTenant(ctx context.Context, db Beginner, tenantID uuid.UUID, fn func(context.Context, pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tenant transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String()); err != nil {
		return fmt.Errorf("set tenant: %w", err)
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tenant transaction: %w", err)
	}
	return nil
}

// NullString maps an empty string to NULL and any other value to text.
func NullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
