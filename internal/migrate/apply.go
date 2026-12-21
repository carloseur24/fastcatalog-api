package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	productdomain "github.com/carloseur24/fastcatalog-api/internal/product"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
)

// ApplyResult reports what the migration did.
type ApplyResult struct {
	DryRun       bool     `json:"dry_run"`
	Settings     int      `json:"settings"`
	Categories   int      `json:"categories"`
	Products     int      `json:"products"`
	Images       int      `json:"images"`
	SKUs         int      `json:"skus"`
	Aliases      int      `json:"sku_aliases"`
	Clients      int      `json:"clients"`
	Invoices     int      `json:"invoices"`
	Lines        int      `json:"lines"`
	Movements    int      `json:"movements"`
	PriceChanges int      `json:"price_changes"`
	Issues       []string `json:"issues"`
}

// Apply loads the snapshot into PostgreSQL. It is idempotent: running it twice
// produces the same rows. With dryRun it rolls the transaction back.
func Apply(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, s *Snapshot, dryRun bool) (*ApplyResult, error) {
	result := &ApplyResult{DryRun: dryRun}

	catalog, err := s.Load("catalog")
	if err != nil {
		return nil, err
	}
	categories, err := s.Load("categories")
	if err != nil {
		return nil, err
	}
	config, err := s.Load("config")
	if err != nil {
		return nil, err
	}
	clients, err := s.Load("clients")
	if err != nil {
		return nil, err
	}
	invoices, err := s.Load("invoices")
	if err != nil {
		return nil, err
	}
	movements, err := s.Load("stock_movements")
	if err != nil {
		return nil, err
	}
	priceChanges, err := s.Load("price_changes")
	if err != nil {
		return nil, err
	}
	aliases, err := s.Load("sku_aliases")
	if err != nil {
		return nil, err
	}

	err = platformpg.WithTenant(ctx, pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		runID := uuid.New()
		if _, err := tx.Exec(ctx,
			`INSERT INTO migration_runs (id, phase, status) VALUES ($1, 'apply', 'running')`, runID); err != nil {
			return fmt.Errorf("record migration run: %w", err)
		}

		if result.Settings, err = applySettings(ctx, tx, tenantID, config); err != nil {
			return err
		}
		if result.Categories, err = applyCategories(ctx, tx, tenantID, categories); err != nil {
			return err
		}

		categoryIDs, err := categoryIndex(ctx, tx, tenantID)
		if err != nil {
			return err
		}

		productIDs, err := applyProducts(ctx, tx, tenantID, catalog, categoryIDs, result)
		if err != nil {
			return err
		}
		byProductID := productIDIndex(catalog, productIDs)
		bySku := skuIndex(catalog, productIDs)
		aliasTargets := resolveAliasTargets(aliases, byProductID, bySku)
		// Old SKU aliases resolve historical invoice lines, movements and price
		// changes without minting duplicate placeholder products.
		for alias, id := range aliasTargets {
			if _, exists := bySku[alias]; !exists {
				bySku[alias] = id
			}
		}

		if result.Images, err = applyImages(ctx, tx, tenantID, catalog, productIDs); err != nil {
			return err
		}
		if result.SKUs, err = applySKUs(ctx, tx, tenantID, catalog, productIDs); err != nil {
			return err
		}
		if err := ensurePlaceholderProducts(ctx, tx, tenantID, referencedSkus(invoices, movements, priceChanges), bySku, result); err != nil {
			return err
		}
		if result.Aliases, err = applySKUAliases(ctx, tx, tenantID, aliases, aliasTargets, result); err != nil {
			return err
		}

		clientIDs, err := applyClients(ctx, tx, tenantID, clients)
		if err != nil {
			return err
		}
		result.Clients = len(clients)

		if err := seedFolioPool(ctx, tx, tenantID, invoices); err != nil {
			return err
		}

		invoiceIDs, err := applyInvoices(ctx, tx, tenantID, invoices, clientIDs, result)
		if err != nil {
			return err
		}
		result.Invoices = len(invoiceIDs)

		if result.Lines, err = applyInvoiceLines(ctx, tx, tenantID, invoices, invoiceIDs, bySku, byProductID, result); err != nil {
			return err
		}
		if result.Movements, err = applyMovements(ctx, tx, tenantID, movements, bySku, byProductID, result); err != nil {
			return err
		}
		if result.PriceChanges, err = applyPriceChanges(ctx, tx, tenantID, priceChanges, bySku, byProductID, result); err != nil {
			return err
		}
		if err := applyOpeningBalances(ctx, tx, tenantID); err != nil {
			return err
		}

		if dryRun {
			return errDryRun
		}

		counts, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("encode migration counts: %w", err)
		}
		if _, err := tx.Exec(ctx, `
		UPDATE migration_runs
		   SET status = 'ok', counts = $2, finished_at = now()
		 WHERE id = $1`, runID, counts); err != nil {
			return fmt.Errorf("finish migration run: %w", err)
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

// errDryRun rolls a dry-run migration back after its report is computed.
var errDryRun = errors.New("dry run")

func applySettings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, config []Record) (int, error) {
	upsert := func(section string, value any) error {
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("marshal settings %s: %w", section, err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO tenant_settings (tenant_id, section, value)
			VALUES ($1, $2, $3)
			ON CONFLICT (tenant_id, section) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
			tenantID, section, raw)
		return err
	}

	count := 0
	for _, doc := range config {
		switch doc.ID() {
		case "tenant":
			storefront := map[string]any{}
			for key, value := range doc {
				if key == "$id" || key == "$path" || key == "billing" {
					continue
				}
				storefront[key] = value
			}
			if err := upsert("storefront", storefront); err != nil {
				return count, err
			}
			count++
			if billing := doc.Object("billing"); billing != nil {
				if err := upsert("billing", billing); err != nil {
					return count, err
				}
				count++
			}
		case "counters":
			if err := upsert("counters", withoutMeta(doc)); err != nil {
				return count, err
			}
			count++
		case "syncState":
			if err := upsert("sync_state", withoutMeta(doc)); err != nil {
				return count, err
			}
			count++
		default:
			if err := upsert(doc.ID(), withoutMeta(doc)); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}

func withoutMeta(record Record) map[string]any {
	out := map[string]any{}
	for key, value := range record {
		if key == "$id" || key == "$path" {
			continue
		}
		out[key] = value
	}
	return out
}

func applyCategories(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, categories []Record) (int, error) {
	count := 0
	for _, category := range categories {
		slug := category.ID()
		if slug == "" {
			continue
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO categories (id, tenant_id, slug, name, drive_folder_id, sort_order, source)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (tenant_id, slug) DO UPDATE SET
				name = EXCLUDED.name,
				drive_folder_id = EXCLUDED.drive_folder_id,
				sort_order = EXCLUDED.sort_order,
				source = EXCLUDED.source,
				updated_at = now()`,
			uuid.New(), tenantID, slug, category.Str("name"),
			nullIfEmpty(category.Str("driveFolderId")), category.Int("order"),
			defaultString(category.Str("source"), "manual"))
		if err != nil {
			return count, fmt.Errorf("category %s: %w", slug, err)
		}
		count++

		if parent := category.Str("parentSlug"); parent != "" {
			if _, err := tx.Exec(ctx, `
				UPDATE categories AS child
				   SET parent_id = parent.id
				  FROM categories AS parent
				 WHERE child.tenant_id = $1 AND parent.tenant_id = $1
				   AND child.slug = $2 AND parent.slug = $3`,
				tenantID, slug, parent); err != nil {
				return count, fmt.Errorf("category %s parent: %w", slug, err)
			}
		}
	}
	return count, nil
}

func jsonbObject(obj map[string]any) []byte {
	if len(obj) == 0 {
		return []byte("{}")
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

func categoryIndex(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (map[string]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT id, name, slug FROM categories WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load categories: %w", err)
	}
	defer rows.Close()

	out := map[string]uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		var name, slug string
		if err := rows.Scan(&id, &name, &slug); err != nil {
			return nil, err
		}
		out[name] = id
		out[strings.ToLower(strings.TrimSpace(name))] = id
		out[slug] = id
		out[strings.ToLower(strings.TrimSpace(slug))] = id
	}
	return out, rows.Err()
}

// loadTakenSlugs loads every public segment in the tenant once: canonical and
// historical. The migrator uses it to generate collision-free slugs and to avoid
// handing an old URL to a different product.
func loadTakenSlugs(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `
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

func applyProducts(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, catalog []Record, categories map[string]uuid.UUID, result *ApplyResult) (map[string]uuid.UUID, error) {
	ids := map[string]uuid.UUID{}
	seenSkus := map[string]bool{}
	taken, err := loadTakenSlugs(ctx, tx, tenantID)
	if err != nil {
		return nil, err
	}

	for _, product := range catalog {
		legacyID := product.ID()
		sku := product.Str("sku")
		if sku == "" {
			result.Issues = append(result.Issues, fmt.Sprintf("product %s skipped: no sku", legacyID))
			continue
		}
		if seenSkus[sku] {
			result.Issues = append(result.Issues, fmt.Sprintf("product %s skipped: duplicate sku %s", legacyID, sku))
			continue
		}
		seenSkus[sku] = true

		name := product.Str("name")
		rawSlug := strings.TrimSpace(product.Str("slug"))
		normalizedSlug := productdomain.NormalizeSlug(rawSlug)

		// Preserve a slug already issued by the storefront; only fill a missing
		// one. The demo/legacy row may already exist by SKU without a legacy_id.
		var existingSlug string
		err := tx.QueryRow(ctx, `
			SELECT COALESCE(slug, '')
			  FROM products
			 WHERE tenant_id = $1 AND (legacy_id = $2 OR sku = $3)
			 ORDER BY CASE WHEN legacy_id = $2 THEN 0 ELSE 1 END
			 LIMIT 1`, tenantID, legacyID, sku).Scan(&existingSlug)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("read product slug %s: %w", legacyID, err)
		}

		slug := existingSlug
		if slug == "" {
			base := normalizedSlug
			if base == "" {
				base = productdomain.SlugFromName(name)
			}
			slug = productdomain.UniqueSlug(base, taken)
			taken[slug] = true
			if normalizedSlug != "" && slug != normalizedSlug {
				result.Issues = append(result.Issues,
					fmt.Sprintf("product %s: slug %q already taken, using %q", legacyID, normalizedSlug, slug))
			}
		}

		var categoryID any
		cat := product.Str("category")
		catTrimmed := strings.TrimSpace(cat)
		catLower := strings.ToLower(catTrimmed)
		if id, ok := categories[cat]; ok {
			categoryID = id
		} else if id, ok := categories[catTrimmed]; ok {
			categoryID = id
		} else if id, ok := categories[catLower]; ok {
			categoryID = id
		} else if cat != "" {
			result.Issues = append(result.Issues, fmt.Sprintf("product %s: unknown category %q", legacyID, cat))
		}

		var createdAt any
		if at, ok := product.Time("createdAt"); ok {
			createdAt = at
		} else {
			createdAt = nil
		}

		productUUID, err := uuid.Parse(legacyID)
		if err != nil {
			if pid, pErr := uuid.Parse(product.Str("productId")); pErr == nil {
				productUUID = pid
			} else {
				productUUID = uuid.New()
			}
		}

		var warrantyDays any
		if product.Has("warrantyDays") {
			warrantyDays = product.Int("warrantyDays")
		}
		var ratingValue any
		if product.Has("rating") {
			ratingValue = product.Float("rating")
		}

		// If a product with this SKU already exists without legacy_id, link it first so the upsert hits
		_, _ = tx.Exec(ctx, `
			UPDATE products
			   SET legacy_id = $1
			 WHERE tenant_id = $2 AND sku = $3 AND legacy_id IS NULL`,
			legacyID, tenantID, sku)

		var id uuid.UUID
		err = tx.QueryRow(ctx, `
			INSERT INTO products (
				id, tenant_id, sku, name, slug, catalog_name, description, subcategory,
				search_keywords, category_id, item_type, unit, status, legacy_stock_status,
				quantity, price_ves_minor, price_bcv_minor, price_usd_minor,
				condition, facts, listing, image_adjustments, availability, warranty_days, entry_date,
				rating, review_count,
				legacy_id, created_at, updated_at
			) VALUES (
				$1, $2, $3, $4, $5, $6, $7, $8,
				$9, $10, $11, $12, 'active', $13,
				$14, $15, $16, $17,
				$18, $19, $20, $21, $22, $23, $24,
				$25, $26,
				$27, COALESCE($28, now()), now()
			)
			ON CONFLICT (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL DO UPDATE SET
				sku = EXCLUDED.sku,
				name = EXCLUDED.name,
				slug = CASE
					WHEN products.slug IS NULL OR products.slug = '' THEN EXCLUDED.slug
					ELSE products.slug
				END,
				catalog_name = EXCLUDED.catalog_name,
				description = EXCLUDED.description,
				subcategory = EXCLUDED.subcategory,
				search_keywords = EXCLUDED.search_keywords,
				category_id = EXCLUDED.category_id,
				item_type = EXCLUDED.item_type,
				unit = EXCLUDED.unit,
				status = CASE WHEN products.status = 'retired' THEN 'retired' ELSE 'active' END,
				legacy_stock_status = EXCLUDED.legacy_stock_status,
				price_ves_minor = EXCLUDED.price_ves_minor,
				price_bcv_minor = EXCLUDED.price_bcv_minor,
				price_usd_minor = EXCLUDED.price_usd_minor,
				condition = EXCLUDED.condition,
				facts = EXCLUDED.facts,
				listing = EXCLUDED.listing,
				image_adjustments = EXCLUDED.image_adjustments,
				availability = EXCLUDED.availability,
				warranty_days = EXCLUDED.warranty_days,
				entry_date = EXCLUDED.entry_date,
				rating = EXCLUDED.rating,
				review_count = EXCLUDED.review_count,
				updated_at = now()
			RETURNING id`,
			productUUID, tenantID, sku, name, nullIfEmpty(slug),
			nullIfEmpty(product.Str("catalogName")), product.Str("description"),
			nullIfEmpty(product.Str("subcategory")), product.Strings("searchKeywords"),
			categoryID, nullIfEmpty(product.Str("itemType")), defaultString(product.Str("unit"), "unidad"),
			nullIfEmpty(product.Str("stockStatus")), product.Int("quantity"),
			MinorUnits(product.Float("price")), MinorUnits(product.Float("priceBcv")), MinorUnits(product.Float("priceUsdt")),
			jsonbObject(product.Object("condition")), jsonbObject(product.Object("facts")), jsonbObject(product.Object("listing")),
			jsonbObject(product.Object("imageAdjustments")),
			nullIfEmpty(product.Str("availability")), warrantyDays, nullIfEmpty(product.Str("entryDate")),
			ratingValue, product.Int("reviewCount"),
			legacyID, createdAt,
		).Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("product %s: %w", legacyID, err)
		}
		ids[legacyID] = id
		result.Products++

		// The raw Firestore value may be an uppercase/accented legacy URL. Keep it
		// alive as an alias, but never let it shadow another product's canonical
		// slug or an existing alias.
		if rawSlug != "" && rawSlug != slug {
			if taken[rawSlug] {
				var owner uuid.UUID
				err := tx.QueryRow(ctx, `
					SELECT product_id FROM product_slug_aliases
					 WHERE tenant_id = $1 AND slug = $2`, tenantID, rawSlug).Scan(&owner)
				switch {
				case err == nil && owner != id:
					result.Issues = append(result.Issues,
						fmt.Sprintf("product %s: raw slug %q is already an alias of another product", legacyID, rawSlug))
				case err != nil && !errors.Is(err, pgx.ErrNoRows):
					return nil, fmt.Errorf("check alias %s: %w", rawSlug, err)
				case errors.Is(err, pgx.ErrNoRows):
					result.Issues = append(result.Issues,
						fmt.Sprintf("product %s: raw slug %q is another product's canonical slug", legacyID, rawSlug))
				}
			} else {
				if _, err := tx.Exec(ctx, `
					INSERT INTO product_slug_aliases (id, tenant_id, slug, product_id)
					VALUES ($1, $2, $3, $4)
					ON CONFLICT (tenant_id, slug) DO NOTHING`,
					uuid.New(), tenantID, rawSlug, id); err != nil {
					return nil, fmt.Errorf("record slug alias %s: %w", rawSlug, err)
				}
				taken[rawSlug] = true
			}
		}

		var current int
		if err := tx.QueryRow(ctx, `
			SELECT quantity FROM products WHERE tenant_id = $1 AND id = $2`,
			tenantID, id).Scan(&current); err != nil {
			return nil, fmt.Errorf("read quantity %s: %w", legacyID, err)
		}
		if delta := product.Int("quantity") - current; delta != 0 {
			if _, _, err := stockpostgres.NewRepository().Apply(ctx, tx, tenantID, stock.Movement{
				ProductID:   id,
				Delta:       delta,
				Reason:      "migration_adjust",
				ExternalRef: fmt.Sprintf("migrate-adjust:%s:%d", legacyID, product.Int("quantity")),
			}); err != nil {
				return nil, fmt.Errorf("adjust quantity %s: %w", legacyID, err)
			}
		}
	}
	return ids, nil
}

func applyImages(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, catalog []Record, products map[string]uuid.UUID) (int, error) {
	count := 0
	for _, product := range catalog {
		productID, ok := products[product.ID()]
		if !ok {
			continue
		}

		seen := map[string]bool{}
		order := 0

		primary := product.Str("drive_file_id")
		if primary != "" {
			seen[primary] = true
			if err := upsertImage(ctx, tx, tenantID, productID, &primary, nil, "image", "primary", order, nil, nil); err != nil {
				return count, err
			}
			order++
			count++
		}

		imageURL := product.Str("imageUrl")
		if imageURL != "" && !seen[imageURL] {
			seen[imageURL] = true
			role := "gallery"
			if order == 0 {
				role = "primary"
			}
			if err := upsertImage(ctx, tx, tenantID, productID, nil, &imageURL, "image", role, order, nil, nil); err != nil {
				return count, err
			}
			order++
			count++
		}

		for _, fileID := range product.Strings("drive_file_ids") {
			if fileID == "" || seen[fileID] {
				continue
			}
			seen[fileID] = true
			role := "gallery"
			if order == 0 {
				role = "primary"
			}
			if err := upsertImage(ctx, tx, tenantID, productID, &fileID, nil, "image", role, order, nil, nil); err != nil {
				return count, err
			}
			order++
			count++
		}

		for _, m := range product.ObjectSlice("media") {
			driveID := m.Str("driveFileId")
			mediaURL := m.Str("url")
			mediaType := m.Str("type")
			if mediaType == "" {
				mediaType = "image"
			}
			key := driveID
			if key == "" {
				key = mediaURL
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			role := "gallery"
			if order == 0 {
				role = "primary"
			}
			var pDrive, pURL *string
			if driveID != "" {
				pDrive = &driveID
			}
			if mediaURL != "" {
				pURL = &mediaURL
			}
			var pPoster, pAlt *string
			if poster := m.Str("posterUrl"); poster != "" {
				pPoster = &poster
			}
			if alt := m.Str("alt"); alt != "" {
				pAlt = &alt
			}
			if err := upsertImage(ctx, tx, tenantID, productID, pDrive, pURL, mediaType, role, order, pPoster, pAlt); err != nil {
				return count, err
			}
			order++
			count++
		}
	}
	return count, nil
}

func upsertImage(ctx context.Context, tx pgx.Tx, tenantID, productID uuid.UUID, fileID, url *string, mediaType, role string, position int, posterURL, alt *string) error {
	if mediaType == "" {
		mediaType = "image"
	}
	if fileID != nil && *fileID != "" {
		_, err := tx.Exec(ctx, `
			INSERT INTO product_images (id, tenant_id, product_id, drive_file_id, url, media_type, role, sort_order, poster_url, alt)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (product_id, drive_file_id) DO UPDATE SET
				url = EXCLUDED.url,
				media_type = EXCLUDED.media_type,
				role = EXCLUDED.role,
				sort_order = EXCLUDED.sort_order,
				poster_url = EXCLUDED.poster_url,
				alt = EXCLUDED.alt`,
			uuid.New(), tenantID, productID, *fileID, url, mediaType, role, position, posterURL, alt)
		if err != nil {
			return fmt.Errorf("image %s: %w", *fileID, err)
		}
		return nil
	}
	if url != nil && *url != "" {
		_, err := tx.Exec(ctx, `
			INSERT INTO product_images (id, tenant_id, product_id, drive_file_id, url, media_type, role, sort_order, poster_url, alt)
			VALUES ($1, $2, $3, NULL, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (product_id, url) WHERE url IS NOT NULL DO UPDATE SET
				media_type = EXCLUDED.media_type,
				role = EXCLUDED.role,
				sort_order = EXCLUDED.sort_order,
				poster_url = EXCLUDED.poster_url,
				alt = EXCLUDED.alt`,
			uuid.New(), tenantID, productID, *url, mediaType, role, position, posterURL, alt)
		if err != nil {
			return fmt.Errorf("image url %s: %w", *url, err)
		}
		return nil
	}
	return nil
}

func applySKUs(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, catalog []Record, products map[string]uuid.UUID) (int, error) {
	count := 0
	for _, product := range catalog {
		productID, ok := products[product.ID()]
		if !ok {
			continue
		}
		sku := product.Str("sku")
		if sku == "" {
			continue
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO product_skus (id, tenant_id, product_id, sku)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (product_id, sku) DO NOTHING`,
			uuid.New(), tenantID, productID, sku)
		if err != nil {
			return count, fmt.Errorf("sku %s: %w", sku, err)
		}
		count++
	}
	return count, nil
}

func applyClients(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, clients []Record) (map[string]uuid.UUID, error) {
	ids := map[string]uuid.UUID{}
	for _, client := range clients {
		var id uuid.UUID
		var lastInvoiceAt any
		if at, ok := client.Time("lastInvoiceAt"); ok {
			lastInvoiceAt = at
		}
		err := tx.QueryRow(ctx, `
			INSERT INTO clients (id, tenant_id, id_number, name, phone, address, email, notes,
				last_invoice_at, invoice_count, legacy_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL DO UPDATE SET
				id_number = EXCLUDED.id_number,
				name = EXCLUDED.name,
				phone = EXCLUDED.phone,
				address = EXCLUDED.address,
				email = EXCLUDED.email,
				notes = EXCLUDED.notes,
				last_invoice_at = EXCLUDED.last_invoice_at,
				invoice_count = EXCLUDED.invoice_count,
				updated_at = now()
			RETURNING id`,
			uuid.New(), tenantID, nullIfEmpty(client.Str("idNumber")), defaultString(client.Str("name"), "Cliente"),
			nullIfEmpty(client.Str("phone")), nullIfEmpty(client.Str("address")),
			nullIfEmpty(client.Str("email")), nullIfEmpty(client.Str("notes")),
			lastInvoiceAt, client.Int("invoiceCount"), client.ID(),
		).Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("client %s: %w", client.ID(), err)
		}
		ids[strings.ToLower(client.ID())] = id
		if idNumber := client.Str("idNumber"); idNumber != "" {
			ids[strings.ToLower(idNumber)] = id
		}
	}
	return ids, nil
}

func seedFolioPool(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, invoices []Record) error {
	maxFolio := 0
	for _, invoice := range invoices {
		if folio, err := strconv.Atoi(invoice.Str("folio")); err == nil && folio > maxFolio {
			maxFolio = folio
		}
	}
	start := maxFolio + 1
	if start < 1 {
		start = 1
	}

	_, err := tx.Exec(ctx, `
		INSERT INTO folio_ranges (id, tenant_id, device_id, start_folio, end_folio, next_folio, status)
		SELECT $1, $2, NULL, $3, 9999, $3, 'active'
		 WHERE NOT EXISTS (SELECT 1 FROM folio_ranges WHERE tenant_id = $2)`,
		uuid.New(), tenantID, start)
	if err != nil {
		return fmt.Errorf("seed folio pool: %w", err)
	}
	return nil
}

func applyInvoices(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, invoices []Record, clients map[string]uuid.UUID, result *ApplyResult) (map[string]uuid.UUID, error) {
	ids := map[string]uuid.UUID{}
	seenFolios := map[int]bool{}

	for _, invoice := range invoices {
		folio, err := strconv.Atoi(invoice.Str("folio"))
		if err != nil || folio <= 0 {
			result.Issues = append(result.Issues, fmt.Sprintf("invoice %s skipped: unparseable folio %q", invoice.ID(), invoice.Str("folio")))
			continue
		}
		if seenFolios[folio] {
			result.Issues = append(result.Issues, fmt.Sprintf("invoice %s skipped: duplicate folio %d", invoice.ID(), folio))
			continue
		}
		seenFolios[folio] = true

		clientID := resolveClient(invoice, clients)
		clientSnapshot := map[string]any{
			"name":     invoice.Str("clientName"),
			"idNumber": invoice.Str("clientIdNumber"),
			"phone":    invoice.Str("clientPhone"),
			"address":  invoice.Str("clientAddr"),
			"email":    invoice.Str("clientEmail"),
		}
		clientRaw, _ := json.Marshal(clientSnapshot)

		receipt := invoice.Object("receipt")
		if receipt == nil {
			receipt = map[string]any{}
		}
		receiptRaw, _ := json.Marshal(receipt)

		issuedAt, ok := invoice.Time("issuedAt")
		if !ok {
			issuedAt, ok = invoice.Time("date")
		}
		if !ok {
			issuedAt, _ = invoice.Time("createdAt")
		}
		if issuedAt.IsZero() {
			issuedAt = nowUTC()
		}

		legacyStatus := invoice.Str("status")
		stockStatus := invoice.Str("stockStatus")
		if stockStatus != "applied" && stockStatus != "pending" {
			stockStatus = "pending"
			if legacyStatus == "synced" {
				stockStatus = "applied"
			}
		}
		pdfStatus := invoice.Str("pdfStatus")
		if pdfStatus != "synced" && pdfStatus != "pending_drive" {
			pdfStatus = "pending_drive"
			if invoice.Str("pdfDriveFileId") != "" {
				pdfStatus = "synced"
			}
		}
		var createdAt any
		if at, ok := invoice.Time("createdAt"); ok {
			createdAt = at
		} else {
			createdAt = issuedAt
		}

		var id uuid.UUID
		err = tx.QueryRow(ctx, `
			INSERT INTO invoices (
				id, tenant_id, folio, folio_range_id, device_id, user_id, client_id,
				client_snapshot, receipt_snapshot, currency, subtotal_minor, total_minor,
				rate_snapshot, issued_at, status, legacy_status, stock_status, sync_error,
				pdf_drive_file_id, pdf_status, idempotency_key, legacy_id, created_at
			) VALUES (
				$1, $2, $3, NULL, NULL, NULL, $4,
				$5, $6, $7, $8, $9,
				NULL, $10, 'issued', $11, $12, $13,
				$14, $15, $16, $17, COALESCE($18, now())
			)
			ON CONFLICT (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL DO UPDATE SET
				folio = EXCLUDED.folio,
				client_id = EXCLUDED.client_id,
				client_snapshot = EXCLUDED.client_snapshot,
				receipt_snapshot = EXCLUDED.receipt_snapshot,
				currency = EXCLUDED.currency,
				subtotal_minor = EXCLUDED.subtotal_minor,
				total_minor = EXCLUDED.total_minor,
				issued_at = EXCLUDED.issued_at,
				legacy_status = EXCLUDED.legacy_status,
				stock_status = EXCLUDED.stock_status,
				sync_error = EXCLUDED.sync_error,
				pdf_drive_file_id = EXCLUDED.pdf_drive_file_id,
				pdf_status = EXCLUDED.pdf_status,
				updated_at = now()
			RETURNING id`,
			recordUUID(invoice), tenantID, folio, clientID,
			clientRaw, receiptRaw, defaultString(invoice.Str("currency"), "USD"),
			MinorUnits(invoice.Float("subtotal")), MinorUnits(invoice.Float("total")),
			issuedAt, legacyStatus, stockStatus, nullIfEmpty(invoice.Str("syncError")),
			nullIfEmpty(invoice.Str("pdfDriveFileId")), pdfStatus, "legacy:"+invoice.ID(), invoice.ID(), createdAt,
		).Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("invoice %s: %w", invoice.ID(), err)
		}
		ids[invoice.ID()] = id
	}
	return ids, nil
}

func resolveClient(invoice Record, clients map[string]uuid.UUID) any {
	if idNumber := invoice.Str("clientIdNumber"); idNumber != "" {
		if id, ok := clients[strings.ToLower(idNumber)]; ok {
			return id
		}
	}
	if clientID := invoice.Str("clientId"); clientID != "" {
		if id, ok := clients[strings.ToLower(clientID)]; ok {
			return id
		}
	}
	return nil
}

func skuIndex(catalog []Record, products map[string]uuid.UUID) map[string]uuid.UUID {
	out := make(map[string]uuid.UUID, len(catalog))
	for _, product := range catalog {
		id, ok := products[product.ID()]
		if !ok {
			continue
		}
		if sku := product.Str("sku"); sku != "" {
			out[sku] = id
		}
	}
	return out
}

// productIDIndex resolves references to the stable Firestore product UUID.
// Both the document id (`$id`/legacy_id) and the `productId` field are indexed,
// because older movements and alias documents use one or the other.
func productIDIndex(catalog []Record, products map[string]uuid.UUID) map[string]uuid.UUID {
	out := make(map[string]uuid.UUID, len(catalog)*2)
	for _, product := range catalog {
		id, ok := products[product.ID()]
		if !ok {
			continue
		}
		out[strings.ToLower(product.ID())] = id
		if productID := strings.TrimSpace(product.Str("productId")); productID != "" {
			out[strings.ToLower(productID)] = id
		}
	}
	return out
}

// resolveAliasTargets maps each Firestore `sku_aliases/{alias}` document to
// its current product. Production aliases carry both `productId` and the
// current `sku`; either one is enough to keep the historical link alive.
func resolveAliasTargets(aliases []Record, byProductID, bySku map[string]uuid.UUID) map[string]uuid.UUID {
	targets := make(map[string]uuid.UUID, len(aliases))
	for _, alias := range aliases {
		name := strings.TrimSpace(alias.ID())
		if name == "" {
			continue
		}
		if ref := strings.TrimSpace(alias.Str("productId")); ref != "" {
			if id, ok := byProductID[strings.ToLower(ref)]; ok {
				targets[name] = id
				continue
			}
		}
		if sku := strings.TrimSpace(alias.Str("sku")); sku != "" {
			if id, ok := bySku[sku]; ok {
				targets[name] = id
			}
		}
	}
	return targets
}

func resolveProductReference(rec Record, bySku, byProductID map[string]uuid.UUID) (uuid.UUID, bool) {
	if ref := strings.TrimSpace(rec.Str("productId")); ref != "" {
		if id, ok := byProductID[strings.ToLower(ref)]; ok {
			return id, true
		}
	}
	if sku := strings.TrimSpace(rec.Str("sku")); sku != "" {
		if id, ok := bySku[sku]; ok {
			return id, true
		}
	}
	return uuid.Nil, false
}

func referencedSkus(invoices, movements, priceChanges []Record) []string {
	var out []string
	for _, invoice := range invoices {
		for _, item := range invoice.ObjectSlice("items") {
			if sku := strings.TrimSpace(item.Str("sku")); sku != "" {
				out = append(out, sku)
			}
		}
	}
	for _, movement := range movements {
		if sku := strings.TrimSpace(movement.Str("sku")); sku != "" {
			out = append(out, sku)
		}
	}
	for _, change := range priceChanges {
		if sku := strings.TrimSpace(change.Str("sku")); sku != "" {
			out = append(out, sku)
		}
	}
	return out
}

func applySKUAliases(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, aliases []Record, targets map[string]uuid.UUID, result *ApplyResult) (int, error) {
	count := 0
	for _, alias := range aliases {
		aliasSku := strings.TrimSpace(alias.ID())
		if aliasSku == "" {
			continue
		}
		productID, ok := targets[aliasSku]
		if !ok {
			result.Issues = append(result.Issues, fmt.Sprintf("sku alias %s skipped: unresolved product", aliasSku))
			continue
		}
		kind := strings.TrimSpace(alias.Str("kind"))
		if kind != "sku" && kind != "slug" {
			kind = "sku"
		}
		var createdAt any
		if at, ok := alias.Time("renamedAt"); ok {
			createdAt = at
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO sku_aliases (id, tenant_id, alias_sku, product_id, kind, created_at)
			VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()))
			ON CONFLICT (tenant_id, alias_sku) DO UPDATE SET
				product_id = EXCLUDED.product_id,
				kind = EXCLUDED.kind`,
			uuid.New(), tenantID, aliasSku, productID, kind, createdAt); err != nil {
			return count, fmt.Errorf("sku alias %s: %w", aliasSku, err)
		}
		if kind == "slug" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO product_slug_aliases (id, tenant_id, slug, product_id)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (tenant_id, slug) DO NOTHING`,
				uuid.New(), tenantID, aliasSku, productID); err != nil {
				return count, fmt.Errorf("slug alias %s: %w", aliasSku, err)
			}
		}
		count++
	}
	return count, nil
}

// ensurePlaceholderProducts gives historical references an anchor when their
// SKU no longer exists in the catalog. The product is retired, has no legacy
// id, and is invisible to the storefront, but invoice lines, price history and
// the stock ledger keep their links instead of dropping rows.
func ensurePlaceholderProducts(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, skus []string, bySku map[string]uuid.UUID, result *ApplyResult) error {
	seen := map[string]bool{}
	for _, sku := range skus {
		if sku == "" || seen[sku] {
			continue
		}
		seen[sku] = true
		if _, ok := bySku[sku]; ok {
			continue
		}

		var id uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO products (id, tenant_id, sku, name, status, description, unit, legacy_id)
			SELECT $1, $2, $3, $4, 'retired', '', 'unidad', NULL
			 WHERE NOT EXISTS (
				SELECT 1 FROM products
				 WHERE tenant_id = $2 AND sku = $3 AND status = 'retired'
			 )
			RETURNING id`,
			uuid.New(), tenantID, sku, "[retired] "+sku).Scan(&id)
		if err != nil {
			if err := tx.QueryRow(ctx, `
				SELECT id FROM products
				 WHERE tenant_id = $1 AND sku = $2 AND status = 'retired'
				 LIMIT 1`, tenantID, sku).Scan(&id); err != nil {
				return fmt.Errorf("placeholder %s: %w", sku, err)
			}
		}
		bySku[sku] = id
		result.Issues = append(result.Issues, fmt.Sprintf("product %q no longer exists; kept as a retired placeholder for history", sku))
	}
	return nil
}

func nowUTC() time.Time { return time.Now().UTC() }

// recordUUID preserves a Firestore document id when it is already a UUID, so
// migrated invoices, movements and price changes keep their external identity.
func recordUUID(rec Record) uuid.UUID {
	if id, err := uuid.Parse(rec.ID()); err == nil {
		return id
	}
	if id, err := uuid.Parse(rec.Str("id")); err == nil {
		return id
	}
	return uuid.New()
}

func applyInvoiceLines(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, invoices []Record, invoiceIDs map[string]uuid.UUID, bySku, byProductID map[string]uuid.UUID, result *ApplyResult) (int, error) {
	count := 0
	for _, invoice := range invoices {
		invoiceID, ok := invoiceIDs[invoice.ID()]
		if !ok {
			continue
		}
		for position, item := range invoice.ObjectSlice("items") {
			sku := item.Str("sku")
			var productID any
			if id, ok := resolveProductReference(item, bySku, byProductID); ok {
				productID = id
			} else if sku != "" {
				result.Issues = append(result.Issues, fmt.Sprintf("invoice %s line %d: unknown sku %q", invoice.ID(), position+1, sku))
			}

			qty := item.Int("qty")
			if qty <= 0 {
				qty = 1
			}
			unitPrice := MinorUnits(item.Float("price"))

			_, err := tx.Exec(ctx, `
				INSERT INTO invoice_lines (id, tenant_id, invoice_id, position, product_id, sku,
					name_snapshot, unit_price_minor, qty, line_total_minor)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				ON CONFLICT (invoice_id, position) DO UPDATE SET
					product_id = EXCLUDED.product_id,
					sku = EXCLUDED.sku,
					name_snapshot = EXCLUDED.name_snapshot,
					unit_price_minor = EXCLUDED.unit_price_minor,
					qty = EXCLUDED.qty,
					line_total_minor = EXCLUDED.line_total_minor`,
				uuid.New(), tenantID, invoiceID, position+1, productID, nullIfEmpty(sku),
				defaultString(item.Str("desc"), sku), unitPrice, qty, unitPrice*int64(qty))
			if err != nil {
				return count, fmt.Errorf("invoice %s line %d: %w", invoice.ID(), position+1, err)
			}
			count++
		}
	}
	return count, nil
}

func applyMovements(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, movements []Record, bySku, byProductID map[string]uuid.UUID, result *ApplyResult) (int, error) {
	count := 0
	for _, movement := range movements {
		sku := movement.Str("sku")
		productID, ok := resolveProductReference(movement, bySku, byProductID)
		if !ok {
			result.Issues = append(result.Issues, fmt.Sprintf("movement %s: unknown sku %q", movement.ID(), sku))
			continue
		}

		var createdAt any
		if at, ok := movement.Time("at"); ok {
			createdAt = at
		}

		legacyStatus := movement.Str("status")
		status := "applied"
		switch legacyStatus {
		case "pending":
			status = "pending"
		case "failed":
			status = "failed"
		}

		_, err := tx.Exec(ctx, `
			INSERT INTO stock_movements (id, tenant_id, product_id, delta, before, after,
				reason, actor_label, external_ref, status, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, COALESCE($11, now()))
			ON CONFLICT (tenant_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING`,
			recordUUID(movement), tenantID, productID, movement.Int("delta"), movement.Int("before"),
			movement.Int("after"), defaultString(movement.Str("reason"), "legacy"),
			nullIfEmpty(movement.Str("actor")), movement.ID(), status, createdAt)
		if err != nil {
			return count, fmt.Errorf("movement %s: %w", movement.ID(), err)
		}
		count++
	}
	return count, nil
}

func applyPriceChanges(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, changes []Record, bySku, byProductID map[string]uuid.UUID, result *ApplyResult) (int, error) {
	count := 0
	for _, change := range changes {
		productID, ok := resolveProductReference(change, bySku, byProductID)
		if !ok {
			result.Issues = append(result.Issues, fmt.Sprintf("price change %s: unknown sku %q", change.ID(), change.Str("sku")))
			continue
		}

		before := change.Object("before")
		after := change.Object("after")
		beforeRaw, _ := json.Marshal(before)
		afterRaw, _ := json.Marshal(after)

		var createdAt any
		if at, ok := change.Time("at"); ok {
			createdAt = at
		}

		_, err := tx.Exec(ctx, `
			INSERT INTO price_changes (id, tenant_id, product_id, before_usd_minor, after_usd_minor,
				before, after, actor_label, legacy_id, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
			ON CONFLICT (tenant_id, legacy_id) WHERE legacy_id IS NOT NULL DO NOTHING`,
			recordUUID(change), tenantID, productID,
			MinorUnits(numberFrom(before, "priceUsdt")), MinorUnits(numberFrom(after, "priceUsdt")),
			beforeRaw, afterRaw, nullIfEmpty(change.Str("actor")), change.ID(), createdAt)
		if err != nil {
			return count, fmt.Errorf("price change %s: %w", change.ID(), err)
		}
		count++
	}
	return count, nil
}

func numberFrom(object map[string]any, key string) float64 {
	record := Record(object)
	return record.Float(key)
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// applyOpeningBalances writes one movement per product so that
// sum(movements.delta) equals the imported quantity. Without it every imported
// product would look like drift to the reconciliation job.
func applyOpeningBalances(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO stock_movements (
			id, tenant_id, product_id, delta, before, after, reason, external_ref, status, created_at
		)
		SELECT gen_random_uuid(), p.tenant_id, p.id,
		       p.quantity - COALESCE(SUM(m.delta), 0),
		       0,
		       p.quantity - COALESCE(SUM(m.delta), 0),
		       'opening_balance',
		       'opening:' || COALESCE(p.legacy_id, p.id::text),
		       'applied',
		       p.created_at
		  FROM products p
		  LEFT JOIN stock_movements m
		    ON m.product_id = p.id AND m.tenant_id = p.tenant_id
		 WHERE p.tenant_id = $1
		 GROUP BY p.id, p.tenant_id, p.quantity, p.legacy_id, p.created_at
		HAVING p.quantity - COALESCE(SUM(m.delta), 0) <> 0
		ON CONFLICT (tenant_id, external_ref) WHERE external_ref IS NOT NULL DO NOTHING`, tenantID)
	if err != nil {
		return fmt.Errorf("opening balances: %w", err)
	}
	return nil
}
