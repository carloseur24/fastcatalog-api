// Package postgres implements the product repository and importer ports.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	"github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/platform/textutil"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
)

// Repository is the PostgreSQL adapter for the product application.
type Repository struct {
	pool  *pgxpool.Pool
	stock stock.Repository
}

// NewRepository builds a product repository. The stock repository is injected
// so product writes use the stock context instead of reaching into its tables.
func NewRepository(pool *pgxpool.Pool, stockRepo stock.Repository) *Repository {
	return &Repository{pool: pool, stock: stockRepo}
}

const productColumns = `
	p.id, p.sku, p.name, COALESCE(p.slug, ''), p.description,
	p.category_id, COALESCE(c.name, ''), COALESCE(c.slug, ''),
	COALESCE(p.item_type, ''), p.unit, p.status, p.quantity,
	p.price_ves_minor, p.price_bcv_minor, p.price_usd_minor, p.updated_at,
	COALESCE(p.catalog_name, ''), p.search_keywords,
	COALESCE(p.condition, '{}'::jsonb), COALESCE(p.facts, '{}'::jsonb),
	COALESCE(p.listing, '{}'::jsonb),
	COALESCE(p.availability, ''), p.warranty_days, COALESCE(p.entry_date, ''),
	COALESCE(p.image_adjustments, '{}'::jsonb)`

const productFrom = `
	  FROM products p
	  LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id`

func scanProduct(row pgx.Row) (product.Product, error) {
	var p product.Product
	var condition, facts, listing, adjustments []byte
	err := row.Scan(&p.ID, &p.SKU, &p.Name, &p.Slug, &p.Description,
		&p.CategoryID, &p.Category, &p.CategorySlug,
		&p.ItemType, &p.Unit, &p.Status, &p.Quantity,
		&p.PriceVESMinor, &p.PriceBCVMinor, &p.PriceUSDMinor, &p.UpdatedAt,
		&p.CatalogName, &p.SearchKeywords,
		&condition, &facts, &listing,
		&p.Availability, &p.WarrantyDays, &p.EntryDate,
		&adjustments)
	if err != nil {
		return p, err
	}
	p.Condition = decodeObject(condition)
	p.Facts = decodeObject(facts)
	p.Listing = decodeObject(listing)
	p.ImageAdjustments = decodeObject(adjustments)
	return p, nil
}

// decodeObject turns a JSONB column into an optional object. A malformed or
// empty value is treated as absent, like the storefront decoder.
func decodeObject(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded) == 0 {
		return nil
	}
	return decoded
}

func (r *Repository) List(ctx context.Context, tenantID uuid.UUID, filter product.ListFilter) (product.ListResult, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT`+productColumns+productFrom+`
		 WHERE p.tenant_id = $1
		   AND ($2 = '' OR p.status = $2)
		   AND ($3 = '' OR p.sku > $3)
		 ORDER BY p.sku
		 LIMIT $4`, tenantID, filter.Status, filter.Cursor, filter.Limit+1)
	if err != nil {
		return product.ListResult{}, fmt.Errorf("list products: %w", err)
	}
	defer rows.Close()

	result := product.ListResult{Items: []product.Product{}}
	for rows.Next() {
		p, err := scanProduct(rows)
		if err != nil {
			return product.ListResult{}, fmt.Errorf("scan product: %w", err)
		}
		result.Items = append(result.Items, p)
	}
	if err := rows.Err(); err != nil {
		return product.ListResult{}, fmt.Errorf("iterate products: %w", err)
	}
	if len(result.Items) > filter.Limit {
		result.Items = result.Items[:filter.Limit]
		result.NextCursor = result.Items[len(result.Items)-1].SKU
	}
	return result, nil
}

func (r *Repository) Get(ctx context.Context, tenantID, id uuid.UUID) (*product.Product, error) {
	return get(ctx, r.pool, tenantID, id)
}

func get(ctx context.Context, exec pg.Executor, tenantID, id uuid.UUID) (*product.Product, error) {
	p, err := scanProduct(exec.QueryRow(ctx, `
		SELECT`+productColumns+productFrom+`
		 WHERE p.tenant_id = $1 AND p.id = $2`, tenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, product.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get product: %w", err)
	}
	return &p, nil
}

// takenSlugs is every public segment a new slug must avoid: canonical slugs and
// historical aliases. Both sets are tenant-scoped.
func takenSlugs(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) (map[string]bool, error) {
	rows, err := exec.Query(ctx, `
		SELECT slug FROM products WHERE tenant_id = $1 AND slug IS NOT NULL
		UNION
		SELECT slug FROM product_slug_aliases WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list taken slugs: %w", err)
	}
	defer rows.Close()

	taken := map[string]bool{}
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, fmt.Errorf("scan taken slug: %w", err)
		}
		taken[slug] = true
	}
	return taken, rows.Err()
}

func uniqueSlug(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, base string) (string, error) {
	taken, err := takenSlugs(ctx, exec, tenantID)
	if err != nil {
		return "", err
	}
	return product.UniqueSlug(base, taken), nil
}

// recordSKURename keeps the old SKU resolvable and the rename history intact.
// `product_skus` stores the current stint; `sku_aliases` is what an old URL or
// an external reference resolves through.
func recordSKURename(ctx context.Context, tx pgx.Tx, tenantID, productID uuid.UUID, oldSKU, newSKU string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE product_skus SET valid_to = now()
		 WHERE tenant_id = $1 AND product_id = $2 AND sku = $3 AND valid_to IS NULL`,
		tenantID, productID, oldSKU); err != nil {
		return fmt.Errorf("close sku stint: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO product_skus (id, tenant_id, product_id, sku)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (product_id, sku) DO NOTHING`,
		uuid.New(), tenantID, productID, newSKU); err != nil {
		return fmt.Errorf("open sku stint: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO sku_aliases (id, tenant_id, alias_sku, product_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, alias_sku) DO UPDATE SET product_id = EXCLUDED.product_id`,
		uuid.New(), tenantID, oldSKU, productID); err != nil {
		return fmt.Errorf("record sku alias: %w", err)
	}
	return nil
}

// encodeOptionalObject marshals a non-nil map for a JSONB COALESCE column.
// nil means "unchanged"; an empty (non-nil) map marshals to `{}` and clears it.
func encodeOptionalObject(value map[string]any) (any, error) {
	if value == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

// mapWriteError turns a slug uniqueness violation (canonical or alias guard)
// into the domain conflict the admin transport already understands.
func mapWriteError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return product.ErrAlreadyExists
	}
	return err
}

func (r *Repository) Create(ctx context.Context, tenantID uuid.UUID, input product.CreateInput, productID uuid.UUID, actor *uuid.UUID) (*product.Product, error) {
	var created *product.Product
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		slug := product.NormalizeSlug(input.Slug)
		if slug == "" {
			generated, err := uniqueSlug(ctx, tx, tenantID, product.SlugFromName(input.Name))
			if err != nil {
				return err
			}
			slug = generated
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO products (id, tenant_id, sku, name, description, slug, category_id,
				item_type, unit, quantity, price_ves_minor, price_bcv_minor, price_usd_minor)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,0,$10,$11,$12)`,
			productID, tenantID, input.SKU, input.Name, input.Description, pg.NullString(slug),
			input.CategoryID, pg.NullString(input.ItemType), input.Unit,
			input.PriceVESMinor, input.PriceBCVMinor, input.PriceUSDMinor)
		if err != nil {
			return mapWriteError(fmt.Errorf("insert product: %w", err))
		}

		if input.Quantity != 0 {
			if _, _, err := r.stock.Apply(ctx, tx, tenantID, stock.Movement{
				ProductID:   productID,
				Delta:       input.Quantity,
				Reason:      "manual_create",
				ActorUserID: actor,
				ExternalRef: "create:" + productID.String(),
			}); err != nil {
				return fmt.Errorf("opening stock: %w", err)
			}
		}

		created, err = get(ctx, tx, tenantID, productID)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actor, Action: "product.create",
			Entity: "product", EntityID: &productID, After: created,
		})
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (r *Repository) Update(ctx context.Context, tenantID, id uuid.UUID, input product.UpdateInput, actor *uuid.UUID) (*product.Product, error) {
	var updated *product.Product
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		// Read the before-state under the row lock: the audit entry must carry the
		// old values, and locking here serializes a slug change with the trigger
		// that records the old slug as an alias.
		beforeRow, err := scanProduct(tx.QueryRow(ctx, `
			SELECT`+productColumns+productFrom+`
			 WHERE p.tenant_id = $1 AND p.id = $2
			 FOR UPDATE OF p`, tenantID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return product.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock product: %w", err)
		}
		before := &beforeRow

		var status *string
		if input.Status != nil {
			value := string(*input.Status)
			status = &value
		}
		var sku any
		if input.SKU != nil {
			sku = *input.SKU
		}
		var slug any
		if input.Slug != nil {
			normalized := product.NormalizeSlug(*input.Slug)
			if normalized == "" {
				return fmt.Errorf("%w: slug is not valid", product.ErrInvalidInput)
			}
			slug = normalized
		}
		adjustments, err := encodeOptionalObject(input.ImageAdjustments)
		if err != nil {
			return fmt.Errorf("encode image adjustments: %w", err)
		}
		condition, err := encodeOptionalObject(input.Condition)
		if err != nil {
			return fmt.Errorf("encode condition: %w", err)
		}
		facts, err := encodeOptionalObject(input.Facts)
		if err != nil {
			return fmt.Errorf("encode facts: %w", err)
		}
		listing, err := encodeOptionalObject(input.Listing)
		if err != nil {
			return fmt.Errorf("encode listing: %w", err)
		}
		// Free-text columns follow the storefront's "empty means unchanged"
		// rule; the API never clears them with an empty string.
		var catalogName, availability, entryDate any
		if input.CatalogName != nil && *input.CatalogName != "" {
			catalogName = *input.CatalogName
		}
		if input.Availability != nil && *input.Availability != "" {
			availability = *input.Availability
		}
		if input.EntryDate != nil && *input.EntryDate != "" {
			entryDate = *input.EntryDate
		}
		tag, err := tx.Exec(ctx, `
			UPDATE products SET
				name = COALESCE($3, name),
				description = COALESCE($4, description),
				slug = COALESCE($5, slug),
				category_id = COALESCE($6, category_id),
				item_type = COALESCE($7, item_type),
				unit = COALESCE($8, unit),
				status = COALESCE($9, status),
				image_adjustments = COALESCE($10, image_adjustments),
				catalog_name = COALESCE($11, catalog_name),
				search_keywords = COALESCE($12, search_keywords),
				condition = COALESCE($13, condition),
				facts = COALESCE($14, facts),
				listing = COALESCE($15, listing),
				availability = COALESCE($16, availability),
				warranty_days = COALESCE($17, warranty_days),
				entry_date = COALESCE($18, entry_date),
				sku = COALESCE($19, sku),
				subcategory = COALESCE($20, subcategory),
				updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, input.Name, input.Description, slug, input.CategoryID,
			input.ItemType, input.Unit, status, adjustments,
			catalogName, input.SearchKeywords, condition, facts, listing,
			availability, input.WarrantyDays, entryDate, sku, input.Subcategory)
		if err != nil {
			return mapWriteError(fmt.Errorf("update product: %w", err))
		}
		if tag.RowsAffected() == 0 {
			return product.ErrNotFound
		}
		if input.SKU != nil && *input.SKU != before.SKU {
			if err := recordSKURename(ctx, tx, tenantID, id, before.SKU, *input.SKU); err != nil {
				return err
			}
		}
		updated, err = get(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actor, Action: "product.update",
			Entity: "product", EntityID: &id, Before: before, After: updated,
		})
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *Repository) UpdatePrice(ctx context.Context, tenantID, id uuid.UUID, prices product.Prices, source string, actorUserID *uuid.UUID) (product.PriceChange, error) {
	var change product.PriceChange
	err := pg.WithTenant(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var beforeVES, beforeBCV, beforeUSD int64
		err := tx.QueryRow(ctx, `
			SELECT price_ves_minor, price_bcv_minor, price_usd_minor
			  FROM products WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			tenantID, id).Scan(&beforeVES, &beforeBCV, &beforeUSD)
		if errors.Is(err, pgx.ErrNoRows) {
			return product.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("read prices: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			UPDATE products SET price_ves_minor = $3, price_bcv_minor = $4,
			       price_usd_minor = $5, updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, prices.VES, prices.BCV, prices.USD); err != nil {
			return fmt.Errorf("update price: %w", err)
		}

		before, _ := json.Marshal(map[string]int64{"ves": beforeVES, "bcv": beforeBCV, "usd": beforeUSD})
		after, _ := json.Marshal(map[string]int64{"ves": prices.VES, "bcv": prices.BCV, "usd": prices.USD})
		if _, err := tx.Exec(ctx, `
			INSERT INTO price_changes (id, tenant_id, product_id, before_usd_minor, after_usd_minor,
				before, after, actor_user_id, source)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			uuid.New(), tenantID, id, beforeUSD, prices.USD,
			before, after, actorUserID, source); err != nil {
			return fmt.Errorf("record price change: %w", err)
		}

		change = product.PriceChange{BeforeUSDMinor: beforeUSD, AfterUSDMinor: prices.USD}
		return audit.Record(ctx, tx, audit.Entry{
			TenantID: tenantID, ActorUserID: actorUserID, Action: "product.price_change",
			Entity: "product", EntityID: &id,
			Before: map[string]int64{"ves": beforeVES, "bcv": beforeBCV, "usd": beforeUSD},
			After:  map[string]int64{"ves": prices.VES, "bcv": prices.BCV, "usd": prices.USD},
		})
	})
	if err != nil {
		return product.PriceChange{}, err
	}
	return change, nil
}

// CatalogRow is the storefront read model. It lives beside the product
// repository so the product columns and their mapping have one owner.
type CatalogRow struct {
	ID             uuid.UUID
	SKU            string
	Name           string
	Slug           string
	CatalogName    string
	Description    string
	Category       string
	CategorySlug   string
	Subcategory    string
	ItemType       string
	Unit           string
	Quantity       int
	PriceVESMinor  int64
	PriceBCVMinor  int64
	PriceUSDMinor  int64
	SearchKeywords []string
	ConditionRaw   []byte
	FactsRaw       []byte
	ListingRaw     []byte
	Availability   string
	WarrantyDays   *int
	EntryDate      string
	Rating         *float64
	ReviewCount    int
	// ImageAdjustmentsRaw is the product's JSONB crop/filter map.
	ImageAdjustmentsRaw []byte
	CreatedAt           time.Time
}

// LoadCatalog reads the active storefront products for one tenant.
func LoadCatalog(ctx context.Context, exec pg.Executor, tenantID uuid.UUID) ([]CatalogRow, error) {
	rows, err := exec.Query(ctx, `
		SELECT p.id, p.sku, p.name, COALESCE(p.slug, ''), COALESCE(p.catalog_name, ''), p.description,
		       COALESCE(c.name, ''), COALESCE(c.slug, ''), COALESCE(p.subcategory, ''),
		       COALESCE(p.item_type, ''), p.unit, p.quantity,
		       p.price_ves_minor, p.price_bcv_minor, p.price_usd_minor,
		       p.search_keywords,
		       COALESCE(p.condition, '{}'::jsonb),
		       COALESCE(p.facts, '{}'::jsonb),
		       COALESCE(p.listing, '{}'::jsonb),
		       COALESCE(p.availability, ''),
		       p.warranty_days,
		       COALESCE(p.entry_date, ''),
		       p.rating, p.review_count,
		       COALESCE(p.image_adjustments, '{}'::jsonb),
		       p.created_at
		  FROM products p
		  LEFT JOIN categories c ON c.id = p.category_id AND c.tenant_id = p.tenant_id
		 WHERE p.tenant_id = $1 AND p.status = 'active'
		 ORDER BY p.sku`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load catalog products: %w", err)
	}
	defer rows.Close()

	out := []CatalogRow{}
	for rows.Next() {
		var row CatalogRow
		if err := rows.Scan(
			&row.ID, &row.SKU, &row.Name, &row.Slug, &row.CatalogName, &row.Description,
			&row.Category, &row.CategorySlug, &row.Subcategory,
			&row.ItemType, &row.Unit, &row.Quantity,
			&row.PriceVESMinor, &row.PriceBCVMinor, &row.PriceUSDMinor,
			&row.SearchKeywords,
			&row.ConditionRaw, &row.FactsRaw, &row.ListingRaw,
			&row.Availability,
			&row.WarrantyDays,
			&row.EntryDate,
			&row.Rating, &row.ReviewCount,
			&row.ImageAdjustmentsRaw,
			&row.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan catalog product: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog products: %w", err)
	}
	return out, nil
}

// ImportWriter is the PostgreSQL adapter for the sheet importer.
type ImportWriter struct {
	stock stock.Repository
}

// NewImportWriter builds the importer adapter.
func NewImportWriter() *ImportWriter {
	return &ImportWriter{stock: stockpostgres.NewRepository()}
}

func (w *ImportWriter) UpsertImported(ctx context.Context, exec pg.Executor, tenantID, runID uuid.UUID, row product.ImportRow) (bool, error) {
	categoryID, err := ensureCategory(ctx, exec, tenantID, row.Category)
	if err != nil {
		return false, err
	}

	var productID uuid.UUID
	var currentSlug string
	err = exec.QueryRow(ctx, `
		SELECT id, COALESCE(slug, '') FROM products
		 WHERE tenant_id = $1 AND sku = $2 AND status <> 'retired'`,
		tenantID, row.SKU).Scan(&productID, &currentSlug)
	created := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !created {
		return false, err
	}

	// A slug is generated once, on creation or when a legacy row has none. An
	// existing slug is never replaced by a sheet re-import.
	var newSlug any
	if created || strings.TrimSpace(currentSlug) == "" {
		slug, err := uniqueSlug(ctx, exec, tenantID, product.SlugFromName(row.Name))
		if err != nil {
			return false, err
		}
		newSlug = slug
	}

	if created {
		productID = uuid.New()
		if _, err := exec.Exec(ctx, `
			INSERT INTO products (id, tenant_id, sku, name, description, slug, category_id,
				item_type, unit, status, quantity, price_ves_minor, price_bcv_minor, price_usd_minor)
			VALUES ($1,$2,$3,$4,'',$5,$6,$7,$8,'active',0,$9,$10,$11)`,
			productID, tenantID, row.SKU, row.Name, newSlug, categoryID, pg.NullString(row.ItemType),
			row.Unit, row.PriceVESMinor, row.PriceBCVMinor, row.PriceUSDMinor); err != nil {
			return false, mapWriteError(fmt.Errorf("insert product: %w", err))
		}
	} else {
		if _, err := exec.Exec(ctx, `
			UPDATE products
			   SET name = $3, category_id = $4, item_type = $5, unit = $6,
			       price_ves_minor = $7, price_bcv_minor = $8, price_usd_minor = $9,
			       slug = COALESCE($10, slug),
			       status = 'active', updated_at = now()
			 WHERE tenant_id = $1 AND id = $2`,
			tenantID, productID, row.Name, categoryID, pg.NullString(row.ItemType), row.Unit,
			row.PriceVESMinor, row.PriceBCVMinor, row.PriceUSDMinor, newSlug); err != nil {
			return false, mapWriteError(fmt.Errorf("update product: %w", err))
		}
	}

	var current int
	if err := exec.QueryRow(ctx, `
		SELECT quantity FROM products WHERE tenant_id = $1 AND id = $2`,
		tenantID, productID).Scan(&current); err != nil {
		return false, err
	}

	if delta := row.Quantity - current; delta != 0 {
		if _, _, err := w.stock.Apply(ctx, exec, tenantID, stock.Movement{
			ProductID:   productID,
			Delta:       delta,
			Reason:      "sheet_sync",
			ExternalRef: fmt.Sprintf("sheet:%s:%s", runID, row.SKU),
		}); err != nil {
			return false, err
		}
	}

	return created, nil
}

func (w *ImportWriter) RetireMissing(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, seen []string) (int, error) {
	tag, err := exec.Exec(ctx, `
		UPDATE products
		   SET status = 'missing_from_source', updated_at = now()
		 WHERE tenant_id = $1
		   AND status = 'active'
		   AND sku <> ALL($2)`, tenantID, seen)
	if err != nil {
		return 0, fmt.Errorf("retire missing products: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func ensureCategory(ctx context.Context, exec pg.Executor, tenantID uuid.UUID, name string) (*uuid.UUID, error) {
	if name == "" {
		return nil, nil
	}
	slug := strings.ToLower(textutil.Slugify(name))
	if slug == "" {
		return nil, nil
	}

	var id uuid.UUID
	err := exec.QueryRow(ctx, `
		SELECT id FROM categories WHERE tenant_id = $1 AND slug = $2`,
		tenantID, slug).Scan(&id)
	if err == nil {
		return &id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	id = uuid.New()
	if _, err := exec.Exec(ctx, `
		INSERT INTO categories (id, tenant_id, slug, name, source)
		VALUES ($1, $2, $3, $4, 'google_sheets')`,
		id, tenantID, slug, name); err != nil {
		return nil, fmt.Errorf("create category %q: %w", name, err)
	}
	return &id, nil
}
