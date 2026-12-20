package migrate

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DeltaResult reports what a delta run changed on top of a full apply.
type DeltaResult struct {
	Applied  *ApplyResult `json:"applied"`
	Missing  int          `json:"missing_from_source"`
	Restored int          `json:"restored"`
}

// Delta applies a newer snapshot on top of an existing import.
//
// Insertions and updates are handled by Apply, which is idempotent. The part
// Apply cannot know about is absence: a product that disappeared from the
// source is marked missing_from_source, never deleted, and a product that
// reappears is reactivated. Placeholder products (legacy_id null) are untouched.
func Delta(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, s *Snapshot) (*DeltaResult, error) {
	catalog, err := s.Load("catalog")
	if err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(catalog))
	for _, product := range catalog {
		if id := product.ID(); id != "" {
			present[id] = true
		}
	}

	before, err := productStatuses(ctx, pool, tenantID)
	if err != nil {
		return nil, err
	}

	applied, err := Apply(ctx, pool, tenantID, s, false)
	if err != nil {
		return nil, err
	}

	result := &DeltaResult{Applied: applied}

	for legacyID, status := range before {
		if !present[legacyID] {
			continue
		}
		if status == "missing_from_source" {
			result.Restored++
		}
	}

	missing := make([]string, 0)
	for legacyID := range before {
		if !present[legacyID] {
			missing = append(missing, legacyID)
		}
	}

	if len(missing) > 0 {
		tag, err := pool.Exec(ctx, `
			UPDATE products
			   SET status = 'missing_from_source', updated_at = now()
			 WHERE tenant_id = $1
			   AND legacy_id = ANY($2)
			   AND status <> 'retired'`, tenantID, missing)
		if err != nil {
			return nil, fmt.Errorf("mark missing products: %w", err)
		}
		result.Missing = int(tag.RowsAffected())
	}

	return result, nil
}

func productStatuses(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) (map[string]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT legacy_id, status
		  FROM products
		 WHERE tenant_id = $1 AND legacy_id IS NOT NULL`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("read product statuses: %w", err)
	}
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var legacyID, status string
		if err := rows.Scan(&legacyID, &status); err != nil {
			return nil, err
		}
		out[legacyID] = status
	}
	return out, rows.Err()
}
