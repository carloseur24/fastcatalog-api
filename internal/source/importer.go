package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/product"
)

// Source fetches the raw sheet grid.
type Source interface {
	Fetch(ctx context.Context) ([][]string, error)
}

// Options configure the circuit breaker and the injected import port.
type Options struct {
	MinRows    int
	MaxDropPct float64
	DryRun     bool
	Importer   *product.ImportService
}

// Result reports one import run.
type Result struct {
	Seen          int      `json:"seen"`
	Created       int      `json:"created"`
	Updated       int      `json:"updated"`
	Missing       int      `json:"missing"`
	Failed        int      `json:"failed"`
	BreakerTriped bool     `json:"breaker_tripped"`
	Issues        []string `json:"issues"`
}

// ErrBreakerTripped means the read looked wrong, so nothing was changed.
var ErrBreakerTripped = errors.New("import circuit breaker tripped")

// Import reads the source and reconciles it into PostgreSQL.
//
// Rules: a successful read marks unseen products missing_from_source (never
// deleted); a failed or implausibly small read trips the breaker and changes
// nothing.
func Import(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, src Source, opts Options) (*Result, error) {
	if opts.MinRows <= 0 {
		opts.MinRows = 50
	}
	if opts.MaxDropPct <= 0 {
		opts.MaxDropPct = 20
	}
	if opts.Importer == nil {
		return nil, errors.New("import: product import service is not configured")
	}

	raw, err := src.Fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch source: %w", err)
	}
	rows := ParseRows(raw)
	result := &Result{Seen: len(rows), Issues: []string{}}

	if len(rows) < opts.MinRows {
		result.BreakerTriped = true
		baseErr := fmt.Errorf("%w: %d rows is below the %d minimum", ErrBreakerTripped, len(rows), opts.MinRows)
		return result, recordBreakerRun(ctx, pool, tenantID, result, baseErr)
	}

	previous, err := lastRowCount(ctx, pool, tenantID)
	if err != nil {
		return nil, err
	}
	if previous > 0 {
		drop := float64(previous-len(rows)) / float64(previous) * 100
		if drop > opts.MaxDropPct {
			result.BreakerTriped = true
			baseErr := fmt.Errorf("%w: rows dropped %.1f%% (limit %.1f%%)",
				ErrBreakerTripped, drop, opts.MaxDropPct)
			return result, recordBreakerRun(ctx, pool, tenantID, result, baseErr)
		}
	}

	hash := hashRows(rows)

	runID := uuid.New()
	importer := opts.Importer
	err = pg.WithTenant(ctx, pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
		INSERT INTO sync_runs (id, tenant_id, status) VALUES ($1, $2, 'running')`,
			runID, tenantID); err != nil {
			return fmt.Errorf("start sync run: %w", err)
		}

		seen := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.SKU == "" {
				result.Failed++
				continue
			}
			seen = append(seen, row.SKU)

			created, err := importer.UpsertImported(ctx, tx, tenantID, runID, product.ImportRow{
				SKU:           row.SKU,
				Name:          row.Name,
				Category:      row.Category,
				ItemType:      row.ItemType,
				Unit:          row.Unit,
				Quantity:      row.Quantity,
				PriceVESMinor: minor(row.PriceVES),
				PriceBCVMinor: minor(row.PriceBCV),
				PriceUSDMinor: minor(row.PriceUSD),
			})
			if err != nil {
				result.Failed++
				result.Issues = append(result.Issues, fmt.Sprintf("%s: %v", row.SKU, err))
				continue
			}
			if created {
				result.Created++
			} else {
				result.Updated++
			}
		}

		missing, err := importer.RetireMissing(ctx, tx, tenantID, seen)
		if err != nil {
			return err
		}
		result.Missing = missing

		report, _ := json.Marshal(result)
		if _, err := tx.Exec(ctx, `
		UPDATE sync_runs
		   SET status = 'ok', rows_seen = $2, rows_created = $3, rows_updated = $4,
		       rows_missing = $5, rows_failed = $6, report = $7, finished_at = now()
		 WHERE tenant_id = $1 AND id = $8`,
			tenantID, result.Seen, result.Created, result.Updated, result.Missing,
			result.Failed, report, runID); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
		INSERT INTO source_snapshots (id, tenant_id, sync_run_id, content_hash, row_count)
		VALUES ($1, $2, $3, $4, $5)`,
			uuid.New(), tenantID, runID, hash, len(rows)); err != nil {
			return err
		}

		if opts.DryRun {
			return errDryRun
		}
		return nil
	})
	if errors.Is(err, errDryRun) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// errDryRun rolls a dry-run import back after its report is computed.
var errDryRun = errors.New("dry run")

func lastRowCount(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) (int, error) {
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COALESCE((
			SELECT row_count FROM source_snapshots
			 WHERE tenant_id = $1
			 ORDER BY created_at DESC LIMIT 1
		), 0)`, tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("read last snapshot: %w", err)
	}
	return count, nil
}

func hashRows(rows []Row) string {
	hash := sha256.New()
	for _, row := range rows {
		_, _ = fmt.Fprintf(hash, "%s|%s|%d|%s|%s|%s\n",
			row.SKU, row.Name, row.Quantity,
			strconv.FormatFloat(row.PriceVES, 'f', -1, 64),
			strconv.FormatFloat(row.PriceBCV, 'f', -1, 64),
			strconv.FormatFloat(row.PriceUSD, 'f', -1, 64))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// recordBreakerRun persists a failed sync_runs row for a tripped breaker and
// returns the wrapped breaker error (joined with any recording failure).
func recordBreakerRun(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, result *Result, cause error) error {
	report, _ := json.Marshal(map[string]any{
		"breaker_tripped": true,
		"seen":            result.Seen,
		"reason":          cause.Error(),
	})
	_, err := pool.Exec(ctx, `
		INSERT INTO sync_runs (
			id, tenant_id, status, rows_seen, rows_created, rows_updated,
			rows_missing, rows_failed, breaker_tripped, report, finished_at
		) VALUES ($1, $2, 'failed', $3, $4, $5, $6, $7, true, $8, now())`,
		uuid.New(), tenantID, result.Seen, result.Created, result.Updated,
		result.Missing, result.Failed, report)
	if err != nil {
		return fmt.Errorf("%w (record breaker run: %w)", cause, err)
	}
	return cause
}

func minor(amount float64) int64 {
	if amount < 0 {
		return -int64(-amount*100 + 0.5)
	}
	return int64(amount*100 + 0.5)
}
