package catalog

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

func setup(t *testing.T) (*pgxpool.Pool, uuid.UUID) {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx := context.Background()
	if err := db.MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	database, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(database.Close)
	if _, err := database.Pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatal(err)
	}
	tenant := uuid.New()
	if _, err := database.Pool.Exec(ctx,
		`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Catalog')`, tenant, "catalog-"+tenant.String()[:8]); err != nil {
		t.Fatal(err)
	}
	return database.Pool, tenant
}

const imageID = "1AbCdEfGhIjKlMnOpQrStUvWxYz"

func seedCatalog(t *testing.T, pool *pgxpool.Pool, tenant uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	categoryID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO categories (id, tenant_id, slug, name, sort_order)
		VALUES ($1, $2, 'ps4', 'PS4', 1)`, categoryID, tenant); err != nil {
		t.Fatal(err)
	}
	productID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO products (id, tenant_id, sku, name, slug, category_id, status, quantity,
			price_ves_minor, price_bcv_minor, price_usd_minor, search_keywords, image_adjustments)
		VALUES ($1,$2,'AAA-1','Uno','aaa-1',$3,'active',3,100,90,10,'{"uno"}',
			'{"1AbCdEfGhIjKlMnOpQrStUvWxYz": {"crop": {"x":0.1,"y":0.2,"w":0.5,"h":0.6}, "filters": {"brightness":110,"contrast":95,"saturation":120}}}'::jsonb)`,
		productID, tenant, categoryID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO product_images (id, tenant_id, product_id, drive_file_id, role, sort_order)
		VALUES ($1,$2,$3,$4,'primary',0)`, uuid.New(), tenant, productID, imageID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO product_images (id, tenant_id, product_id, url, media_type, role, sort_order, poster_url, alt)
		VALUES ($1,$2,$3,'https://example.com/video.mp4','video','gallery',1,'https://example.com/poster.jpg','Demo')`,
		uuid.New(), tenant, productID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO product_slug_aliases (id, tenant_id, slug, product_id)
		VALUES ($1,$2,'uno-viejo',$3)`, uuid.New(), tenant, productID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO sku_aliases (id, tenant_id, alias_sku, product_id, kind)
		VALUES ($1,$2,'AAA-OLD',$3,'sku')`, uuid.New(), tenant, productID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenant_settings (tenant_id, section, value)
		VALUES ($1, 'storefront', '{"title":"Tienda"}')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenant_state (tenant_id, catalog_version) VALUES ($1, 7)
		ON CONFLICT (tenant_id) DO UPDATE SET catalog_version = 7`, tenant); err != nil {
		t.Fatal(err)
	}
}

func TestLoadBuildsSnapshot(t *testing.T) {
	pool, tenant := setup(t)
	seedCatalog(t, pool, tenant)

	snapshot, err := Load(context.Background(), pool, tenant)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if snapshot.Version != 7 || len(snapshot.Products) != 1 || len(snapshot.Categories) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	product := snapshot.Products[0]
	if product.SKU != "AAA-1" || product.Quantity != 3 || len(product.Images) != 1 {
		t.Fatalf("product = %+v", product)
	}
	if product.Images[0] != imageID {
		t.Errorf("images = %v, want [%s]", product.Images, imageID)
	}
	if len(product.Media) != 2 {
		t.Fatalf("media = %+v, want 2 entries", product.Media)
	}
	if product.Media[1].Type != "video" || product.Media[1].URL != "https://example.com/video.mp4" ||
		product.Media[1].PosterURL != "https://example.com/poster.jpg" || product.Media[1].Alt != "Demo" {
		t.Errorf("video media = %+v", product.Media[1])
	}
	if _, ok := product.ImageAdjustments[imageID]; !ok {
		t.Errorf("image_adjustments = %+v, want the seeded crop", product.ImageAdjustments)
	}
	if product.Category != "PS4" {
		t.Errorf("category = %q", product.Category)
	}
	if snapshot.Tenant["title"] != "Tienda" {
		t.Errorf("tenant = %+v", snapshot.Tenant)
	}
	if _, ok := snapshot.ProductBySKU("AAA-1"); !ok {
		t.Error("ProductBySKU did not find the product")
	}
	if _, ok := snapshot.ProductBySKU("NOPE"); ok {
		t.Error("ProductBySKU found a missing product")
	}
	if product, ok := snapshot.ProductBySlug("aaa-1"); !ok || product.SKU != "AAA-1" {
		t.Errorf("ProductBySlug = %+v, ok=%v", product, ok)
	}
	if product, ok := snapshot.ProductByAlias("uno-viejo"); !ok || product.SKU != "AAA-1" {
		t.Errorf("ProductByAlias = %+v, ok=%v", product, ok)
	}
	if product, ok := snapshot.ProductByAlias("AAA-OLD"); !ok || product.SKU != "AAA-1" {
		t.Errorf("ProductByAlias(old sku) = %+v, ok=%v", product, ok)
	}
	if _, ok := snapshot.ProductByAlias("nope"); ok {
		t.Error("ProductByAlias found a missing alias")
	}
}

func TestPageFilterAndBuild(t *testing.T) {
	products := []Product{
		{SKU: "A", Name: "Alpha", Category: "PS4", CategorySlug: "ps4", Quantity: 1},
		{SKU: "B", Name: "Beta", Category: "Switch", CategorySlug: "switch", Quantity: 0},
		{SKU: "C", Name: "Gamma", Category: "PS4", CategorySlug: "ps4", Quantity: 2},
	}
	snapshot := &Snapshot{Products: products, Categories: []Category{}}
	snapshot.Build()
	if _, ok := snapshot.ProductBySKU("B"); !ok {
		t.Fatal("Build did not index B")
	}

	filtered := snapshot.Filter("ps4", "")
	if len(filtered) != 2 {
		t.Fatalf("filtered = %+v", filtered)
	}
	if got := snapshot.Filter("", "beta"); len(got) != 1 || got[0].SKU != "B" {
		t.Fatalf("text filter = %+v", got)
	}
	items, next := Page(filtered, "", 1)
	if len(items) != 1 || next != "A" {
		t.Fatalf("page = %+v next=%q", items, next)
	}
	items, next = Page(filtered, "A", 1)
	if len(items) != 1 || items[0].SKU != "C" || next != "" {
		t.Fatalf("second page = %+v next=%q", items, next)
	}
	if items, next := Page(filtered, "ZZZ", 1); len(items) != 0 || next != "" {
		t.Fatalf("past-end page = %+v next=%q", items, next)
	}
}

func TestCacheWarmsAndInvalidates(t *testing.T) {
	pool, tenant := setup(t)
	seedCatalog(t, pool, tenant)

	cache := NewCache(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Minute)
	first, err := cache.Get(context.Background(), tenant)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if cache.Len() != 1 {
		t.Fatalf("Len = %d", cache.Len())
	}
	second, err := cache.Get(context.Background(), tenant)
	if err != nil {
		t.Fatalf("Get warm: %v", err)
	}
	if first != second {
		t.Fatal("warm Get returned a different snapshot")
	}
	cache.Invalidate(tenant)
	if cache.Len() != 0 {
		t.Fatalf("Len after invalidate = %d", cache.Len())
	}
}

func TestProductJSONIncludesMirroredFields(t *testing.T) {
	product := Product{
		SKU:  "AAA-1",
		Name: "Uno",
		ImageAdjustments: map[string]any{
			imageID: map[string]any{
				"crop":    map[string]any{"x": 0.1, "y": 0.1, "w": 0.5, "h": 0.5},
				"filters": map[string]any{"brightness": 110.0, "contrast": 100.0, "saturation": 100.0},
			},
		},
		Media: []Media{
			{Type: "image", DriveFileID: imageID},
			{Type: "video", URL: "https://example.com/video.mp4", PosterURL: "https://example.com/poster.jpg", Alt: "Demo"},
		},
	}

	raw, err := json.Marshal(product)
	if err != nil {
		t.Fatalf("marshal product: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal product: %v", err)
	}
	if _, ok := decoded["image_adjustments"]; !ok {
		t.Errorf("payload has no image_adjustments: %s", raw)
	}
	media, ok := decoded["media"].([]any)
	if !ok || len(media) != 2 {
		t.Fatalf("media = %v, want 2 entries", decoded["media"])
	}
	video := media[1].(map[string]any)
	if video["type"] != "video" || video["posterUrl"] != "https://example.com/poster.jpg" {
		t.Errorf("video media = %+v", video)
	}
}
