// Package postgres implements the stock ledger repository.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/carloseur24/fastcatalog-api/internal/platform/keyset"
	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
)

// Repository is the PostgreSQL stock adapter.
type Repository struct{}

// NewRepository builds the stock repository.
func NewRepository() *Repository { return &Repository{} }

// Apply records a movement and updates the product projection in the same
// transaction. Replays of the same external reference are serialized with an
// advisory lock and return the stored before/after values.
func (r *Repository) Apply(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, movement stock.Movement) (before, after int, err error) {
	if movement.Delta == 0 {
		return 0, 0, stock.ErrZeroDelta
	}

	if movement.ExternalRef != "" {
		if _, err := exec.Exec(ctx,
			`SELECT pg_advisory_xact_lock(hashtextextended($1 || ':' || $2, 0))`,
			tenantID.String(), movement.ExternalRef); err != nil {
			return 0, 0, fmt.Errorf("lock movement ref: %w", err)
		}
		var existingBefore, existingAfter int
		err := exec.QueryRow(ctx, `
			SELECT before, after FROM stock_movements
			 WHERE tenant_id = $1 AND external_ref = $2`,
			tenantID, movement.ExternalRef).Scan(&existingBefore, &existingAfter)
		if err == nil {
			return existingBefore, existingAfter, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, fmt.Errorf("check movement ref: %w", err)
		}
	}

	if err := exec.QueryRow(ctx, `
		SELECT quantity FROM products
		 WHERE tenant_id = $1 AND id = $2
		 FOR UPDATE`, tenantID, movement.ProductID).Scan(&before); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, stock.ErrProductNotFound
		}
		return 0, 0, fmt.Errorf("lock product: %w", err)
	}

	after = before + movement.Delta
	if _, err := exec.Exec(ctx, `
		UPDATE products SET quantity = $3, updated_at = now()
		 WHERE tenant_id = $1 AND id = $2`, tenantID, movement.ProductID, after); err != nil {
		return 0, 0, fmt.Errorf("update quantity: %w", err)
	}

	if _, err := exec.Exec(ctx, `
		INSERT INTO stock_movements (
			id, tenant_id, product_id, delta, before, after, reason,
			actor_user_id, actor_device_id, invoice_id, external_ref, status
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'applied')`,
		uuid.New(), tenantID, movement.ProductID, movement.Delta, before, after,
		movement.Reason, movement.ActorUserID, movement.ActorDeviceID,
		movement.InvoiceID, pg.NullString(movement.ExternalRef)); err != nil {
		return 0, 0, fmt.Errorf("insert movement: %w", err)
	}

	return before, after, nil
}

// driftSQL is the single definition of projection/ledger disagreement.
const driftSQL = `
	  FROM products p
	  LEFT JOIN stock_movements m
	    ON m.product_id = p.id AND m.tenant_id = p.tenant_id
	 WHERE p.tenant_id = $1
	 GROUP BY p.id, p.sku, p.quantity
	HAVING p.quantity <> COALESCE(SUM(m.delta), 0)`

// Reconcile compares every product projection with the sum of its movements.
func (r *Repository) Reconcile(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) ([]stock.Drift, error) {
	rows, err := exec.Query(ctx, `
		SELECT p.id, p.sku, p.quantity, COALESCE(SUM(m.delta), 0) AS ledger`+driftSQL+`
		 ORDER BY p.sku`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("reconcile: %w", err)
	}
	defer rows.Close()

	var drift []stock.Drift
	for rows.Next() {
		var d stock.Drift
		if err := rows.Scan(&d.ProductID, &d.SKU, &d.Projected, &d.Ledger); err != nil {
			return nil, err
		}
		drift = append(drift, d)
	}
	return drift, rows.Err()
}

// CountDrift returns how many products disagree with the ledger.
func (r *Repository) CountDrift(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) (int, error) {
	var count int
	err := exec.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT p.id`+driftSQL+`
		) AS drifted`, tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count stock drift: %w", err)
	}
	return count, nil
}

// ListMovements reads a tenant-scoped movement page.
func (r *Repository) ListMovements(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, filter stock.ListMovementsFilter) (stock.ListMovementsResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	createdAt, id, hasCursor := decodeMovementCursor(filter.Cursor)
	rows, err := exec.Query(ctx, `
		SELECT m.id, p.sku, m.delta, m.before, m.after, m.reason, m.status,
		       COALESCE(
		           NULLIF(m.actor_label, ''),
		           NULLIF(u.name, ''), NULLIF(u.email, ''),
		           NULLIF(d.name, ''), ''
		       ), m.created_at
		  FROM stock_movements m
		  JOIN products p ON p.id = m.product_id AND p.tenant_id = m.tenant_id
		  LEFT JOIN users u ON u.id = m.actor_user_id AND u.tenant_id = m.tenant_id
		  LEFT JOIN devices d ON d.id = m.actor_device_id AND d.tenant_id = m.tenant_id
		 WHERE m.tenant_id = $1
		   AND ($2 = '' OR p.sku = $2)
		   AND ($3::timestamptz IS NULL OR m.created_at >= $3)
		   AND ($4::timestamptz IS NULL OR m.created_at <= $4)
		   AND ($5::timestamptz IS NULL OR (m.created_at, m.id) < ($5, $6::uuid))
		 ORDER BY m.created_at DESC, m.id DESC
		 LIMIT $7`, tenantID, filter.SKU, nullableTime(filter.From, !filter.From.IsZero()),
		nullableTime(filter.To, !filter.To.IsZero()), nullableTime(createdAt, hasCursor),
		nullableUUID(id, hasCursor), filter.Limit+1)
	if err != nil {
		return stock.ListMovementsResult{}, fmt.Errorf("list movements: %w", err)
	}
	defer rows.Close()

	result := stock.ListMovementsResult{Items: []stock.MovementSummary{}}
	for rows.Next() {
		var item stock.MovementSummary
		if err := rows.Scan(&item.ID, &item.SKU, &item.Delta, &item.Before, &item.After,
			&item.Reason, &item.Status, &item.Actor, &item.CreatedAt); err != nil {
			return stock.ListMovementsResult{}, fmt.Errorf("scan movement: %w", err)
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return stock.ListMovementsResult{}, fmt.Errorf("iterate movements: %w", err)
	}
	if len(result.Items) > filter.Limit {
		result.Items = result.Items[:filter.Limit]
		last := result.Items[len(result.Items)-1]
		result.NextCursor = keyset.Encode(last.CreatedAt.UTC().Format(time.RFC3339Nano), last.ID.String())
	}
	return result, nil
}

func decodeMovementCursor(raw string) (time.Time, uuid.UUID, bool) {
	values, ok := keyset.Decode(raw)
	if !ok || len(values) != 2 {
		return time.Time{}, uuid.Nil, false
	}
	at, err := time.Parse(time.RFC3339Nano, values[0])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	id, err := uuid.Parse(values[1])
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	return at, id, true
}

func nullableTime(at time.Time, ok bool) any {
	if !ok {
		return nil
	}
	return at
}

func nullableUUID(id uuid.UUID, ok bool) any {
	if !ok {
		return nil
	}
	return id
}
