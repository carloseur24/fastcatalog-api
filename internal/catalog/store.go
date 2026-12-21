package catalog

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	productpostgres "github.com/carloseur24/fastcatalog-api/internal/product/postgres"
)

// Load builds a snapshot from PostgreSQL. Every statement is tenant-scoped.
func Load(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) (*Snapshot, error) {
	snapshot := &Snapshot{
		Tenant:     map[string]any{},
		Categories: []Category{},
		Products:   []Product{},
	}

	if err := pool.QueryRow(ctx, `
		SELECT catalog_version FROM tenant_state WHERE tenant_id = $1`,
		tenantID).Scan(&snapshot.Version); err != nil {
		return nil, fmt.Errorf("load catalog version: %w", err)
	}

	var raw []byte
	err := pool.QueryRow(ctx, `
		SELECT value FROM tenant_settings
		 WHERE tenant_id = $1 AND section = 'storefront'`, tenantID).Scan(&raw)
	if err == nil {
		_ = json.Unmarshal(raw, &snapshot.Tenant)
	}

	if snapshot.Categories, err = loadCategories(ctx, pool, tenantID); err != nil {
		return nil, err
	}
	if snapshot.Products, err = loadProducts(ctx, pool, tenantID); err != nil {
		return nil, err
	}
	if snapshot.aliases, err = loadSlugAliases(ctx, pool, tenantID); err != nil {
		return nil, err
	}

	if err := loadImages(ctx, pool, tenantID, snapshot.Products); err != nil {
		return nil, err
	}

	snapshot.Build()
	return snapshot, nil
}

func loadCategories(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) ([]Category, error) {
	rows, err := pool.Query(ctx, `
		SELECT c.id, c.slug, c.name, COALESCE(parent.slug, ''), c.sort_order
		  FROM categories c
		  LEFT JOIN categories parent ON parent.id = c.parent_id AND parent.tenant_id = c.tenant_id
		 WHERE c.tenant_id = $1
		 ORDER BY c.sort_order, c.name`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load categories: %w", err)
	}
	defer rows.Close()

	out := []Category{}
	for rows.Next() {
		var category Category
		if err := rows.Scan(&category.ID, &category.Slug, &category.Name, &category.Parent, &category.SortOrder); err != nil {
			return nil, err
		}
		out = append(out, category)
	}
	return out, rows.Err()
}

func loadProducts(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) ([]Product, error) {
	rows, err := productpostgres.LoadCatalog(ctx, pool, tenantID)
	if err != nil {
		return nil, err
	}

	out := make([]Product, 0, len(rows))
	for _, row := range rows {
		product := Product{
			ID: row.ID, SKU: row.SKU, Name: row.Name, Slug: row.Slug,
			CatalogName: row.CatalogName, Description: row.Description,
			Category: row.Category, CategorySlug: row.CategorySlug,
			Subcategory: row.Subcategory, ItemType: row.ItemType,
			Unit: row.Unit, Quantity: row.Quantity,
			PriceVESMinor: row.PriceVESMinor, PriceBCVMinor: row.PriceBCVMinor,
			PriceUSDMinor: row.PriceUSDMinor, SearchKeywords: row.SearchKeywords,
			Availability: row.Availability, WarrantyDays: row.WarrantyDays,
			EntryDate: row.EntryDate, Rating: row.Rating, ReviewCount: row.ReviewCount,
			CreatedAt: row.CreatedAt,
			Images:    []string{},
		}
		if len(row.ConditionRaw) > 0 {
			var condition map[string]any
			if err := json.Unmarshal(row.ConditionRaw, &condition); err == nil && len(condition) > 0 {
				product.Condition = condition
			}
		}
		if len(row.FactsRaw) > 0 {
			var facts map[string]any
			if err := json.Unmarshal(row.FactsRaw, &facts); err == nil && len(facts) > 0 {
				product.Facts = facts
			}
		}
		if len(row.ListingRaw) > 0 {
			var listing map[string]any
			if err := json.Unmarshal(row.ListingRaw, &listing); err == nil && len(listing) > 0 {
				product.Listing = listing
			}
		}
		if len(row.ImageAdjustmentsRaw) > 0 {
			var adjustments map[string]any
			if err := json.Unmarshal(row.ImageAdjustmentsRaw, &adjustments); err == nil && len(adjustments) > 0 {
				product.ImageAdjustments = adjustments
			}
		}
		out = append(out, product)
	}
	return out, nil
}

func loadSlugAliases(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) (map[string]uuid.UUID, error) {
	rows, err := pool.Query(ctx, `
		SELECT slug, product_id FROM product_slug_aliases
		 WHERE tenant_id = $1
		UNION
		SELECT alias_sku, product_id FROM sku_aliases
		 WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load slug aliases: %w", err)
	}
	defer rows.Close()

	aliases := map[string]uuid.UUID{}
	for rows.Next() {
		var slug string
		var productID uuid.UUID
		if err := rows.Scan(&slug, &productID); err != nil {
			return nil, fmt.Errorf("scan slug alias: %w", err)
		}
		aliases[slug] = productID
	}
	return aliases, rows.Err()
}

func loadImages(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, products []Product) error {
	rows, err := pool.Query(ctx, `
		SELECT product_id, COALESCE(drive_file_id, ''), COALESCE(url, ''),
		       COALESCE(media_type, 'image'), COALESCE(poster_url, ''), COALESCE(alt, '')
		  FROM product_images
		 WHERE tenant_id = $1
		 ORDER BY product_id, sort_order, id`, tenantID)
	if err != nil {
		return fmt.Errorf("load images: %w", err)
	}
	defer rows.Close()

	index := make(map[uuid.UUID]int, len(products))
	for i, product := range products {
		index[product.ID] = i
	}

	for rows.Next() {
		var productID uuid.UUID
		var fileID, url, mediaType, posterURL, alt string
		if err := rows.Scan(&productID, &fileID, &url, &mediaType, &posterURL, &alt); err != nil {
			return err
		}
		position, ok := index[productID]
		if !ok {
			continue
		}
		// `images` is the ordered photo gallery: Drive ids when bound, the
		// legacy URL otherwise. Videos live only in `media`.
		if mediaType == "" || mediaType == "image" {
			switch {
			case fileID != "":
				products[position].Images = append(products[position].Images, fileID)
			case url != "":
				products[position].Images = append(products[position].Images, url)
			}
		}
		if fileID == "" && url == "" {
			continue
		}
		products[position].Media = append(products[position].Media, Media{
			Type:        defaultMediaType(mediaType),
			DriveFileID: fileID,
			URL:         url,
			PosterURL:   posterURL,
			Alt:         alt,
		})
	}
	return rows.Err()
}

func defaultMediaType(value string) string {
	if value == "" {
		return "image"
	}
	return value
}
