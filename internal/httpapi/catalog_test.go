package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/catalog"
)

func (h *harness) get(path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func (h *harness) seedProduct(t *testing.T, sku, name, categorySlug string, priceUSD int64, quantity int) {
	t.Helper()
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	var categoryID uuid.UUID
	err := h.pool.QueryRow(ctx, `
		SELECT id FROM categories WHERE tenant_id = $1 AND slug = $2`,
		tenant, categorySlug).Scan(&categoryID)
	if err != nil {
		categoryID = uuid.New()
		if _, err := h.pool.Exec(ctx, `
			INSERT INTO categories (id, tenant_id, slug, name, sort_order)
			VALUES ($1, $2, $3, $4, 0)`,
			categoryID, tenant, categorySlug, strings.ToUpper(categorySlug)); err != nil {
			t.Fatalf("seed category: %v", err)
		}
	}

	id := uuid.New()
	if _, err := h.pool.Exec(ctx, `
		INSERT INTO products (
			id, tenant_id, sku, name, slug, category_id, quantity,
			price_ves_minor, price_bcv_minor, price_usd_minor, search_keywords
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		id, tenant, sku, name, strings.ToLower(sku), categoryID, quantity,
		priceUSD*100, priceUSD*100, priceUSD, []string{strings.ToLower(name)}); err != nil {
		t.Fatalf("seed product: %v", err)
	}

	if _, err := h.pool.Exec(ctx, `
		INSERT INTO product_images (id, tenant_id, product_id, drive_file_id, role, sort_order)
		VALUES ($1, $2, $3, $4, 'primary', 0)`,
		uuid.New(), tenant, id, "img-"+sku); err != nil {
		t.Fatalf("seed image: %v", err)
	}
}

func TestPublicCatalogBySlugAndAlias(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Producto Uno", "ps4", 1250, 3)
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO product_slug_aliases (id, tenant_id, slug, product_id)
		SELECT $1, $2, 'viejo-aaa', id FROM products WHERE tenant_id = $2 AND sku = 'AAA-1'`,
		uuid.New(), uuid.MustParse(tenantID)); err != nil {
		t.Fatalf("seed alias: %v", err)
	}

	bySlug := h.get("/v1/public/catalog/by-slug/aaa-1", nil)
	if bySlug.Code != http.StatusOK {
		t.Fatalf("by-slug status = %d: %s", bySlug.Code, bySlug.Body.String())
	}
	if got := bySlug.Header().Get("X-Canonical-Slug"); got != "aaa-1" {
		t.Errorf("X-Canonical-Slug = %q", got)
	}
	var product catalog.Product
	if err := json.Unmarshal(bySlug.Body.Bytes(), &product); err != nil {
		t.Fatalf("decode product: %v", err)
	}
	if product.SKU != "AAA-1" || product.Slug != "aaa-1" {
		t.Errorf("product = %+v", product)
	}

	byAlias := h.get("/v1/public/catalog/by-alias/viejo-aaa", nil)
	if byAlias.Code != http.StatusOK {
		t.Fatalf("by-alias status = %d: %s", byAlias.Code, byAlias.Body.String())
	}
	if got := byAlias.Header().Get("X-Canonical-Slug"); got != "aaa-1" {
		t.Errorf("alias X-Canonical-Slug = %q", got)
	}

	if missing := h.get("/v1/public/catalog/by-slug/no-existe", nil); missing.Code != http.StatusNotFound {
		t.Errorf("missing slug status = %d, want 404", missing.Code)
	}
	if missing := h.get("/v1/public/catalog/by-alias/no-existe", nil); missing.Code != http.StatusNotFound {
		t.Errorf("missing alias status = %d, want 404", missing.Code)
	}

	etag := bySlug.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	notModified := h.get("/v1/public/catalog/by-slug/aaa-1", map[string]string{"If-None-Match": etag})
	if notModified.Code != http.StatusNotModified {
		t.Fatalf("304 status = %d", notModified.Code)
	}
}

func TestPublicCatalogWarmPathIssuesNoQueries(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Producto Uno", "ps4", 1250, 3)

	first := h.get("/v1/public/catalog", nil)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d, want 200: %s", first.Code, first.Body.String())
	}

	h.database.Counter.Reset()
	second := h.get("/v1/public/catalog", nil)
	if second.Code != http.StatusOK {
		t.Fatalf("second status = %d, want 200", second.Code)
	}
	if queries := h.database.Counter.Count(); queries != 0 {
		t.Fatalf("warm request issued %d queries, want 0", queries)
	}
}

func TestPublicCatalogETagReturns304(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Producto Uno", "ps4", 1250, 3)

	first := h.get("/v1/public/catalog", nil)
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	if got := first.Header().Get("Cache-Control"); !strings.Contains(got, "s-maxage=60") {
		t.Errorf("Cache-Control = %q", got)
	}

	second := h.get("/v1/public/catalog", map[string]string{"If-None-Match": etag})
	if second.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", second.Code)
	}
}

func TestPublicProductReflectsInvalidation(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Producto Uno", "ps4", 1250, 3)
	tenant := uuid.MustParse(tenantID)

	var before catalog.Product
	rec := h.get("/v1/public/catalog/AAA-1", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if before.PriceUSDMinor != 1250 {
		t.Fatalf("price = %d, want 1250", before.PriceUSDMinor)
	}
	if len(before.Images) != 1 {
		t.Fatalf("images = %v", before.Images)
	}

	if _, err := h.pool.Exec(context.Background(), `
		UPDATE products SET price_usd_minor = 2000
		 WHERE tenant_id = $1 AND sku = 'AAA-1'`, tenant); err != nil {
		t.Fatal(err)
	}
	h.cache.Invalidate(tenant)

	var after catalog.Product
	rec = h.get("/v1/public/catalog/AAA-1", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if after.PriceUSDMinor != 2000 {
		t.Fatalf("price after invalidation = %d, want 2000", after.PriceUSDMinor)
	}
}

func TestPublicCatalogPagination(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 100, 1)
	h.seedProduct(t, "BBB-2", "Dos", "ps4", 100, 1)
	h.seedProduct(t, "CCC-3", "Tres", "ps4", 100, 1)

	first := h.get("/v1/public/catalog?limit=2", nil)
	var page struct {
		Total      int               `json:"total"`
		Items      []catalog.Product `json:"items"`
		NextCursor string            `json:"next_cursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.Total != 3 || len(page.Items) != 2 || page.NextCursor != "BBB-2" {
		t.Fatalf("first page = %+v", page)
	}

	second := h.get("/v1/public/catalog?limit=2&cursor="+page.NextCursor, nil)
	if err := json.Unmarshal(second.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Items) != 1 || page.NextCursor != "" {
		t.Fatalf("second page = %+v", page)
	}
}

func TestPublicCatalogFiltersByCategory(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 100, 1)
	h.seedProduct(t, "BBB-2", "Dos", "switch", 100, 1)

	rec := h.get("/v1/public/catalog?category=switch", nil)
	var page struct {
		Items []catalog.Product `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].SKU != "BBB-2" {
		t.Fatalf("items = %+v", page.Items)
	}
}

func TestPublicProductNotFound(t *testing.T) {
	h := newHarness(t)
	rec := h.get("/v1/public/catalog/NOPE", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}
