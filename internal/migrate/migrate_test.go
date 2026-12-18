package migrate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

const fixtureTenantID = "00000000-0000-0000-0000-000000000001"

func fixture(t *testing.T) *Snapshot {
	t.Helper()
	snapshot, err := OpenSnapshot("testdata/snapshot")
	if err != nil {
		t.Fatalf("OpenSnapshot: %v", err)
	}
	return snapshot
}

func TestMinorUnits(t *testing.T) {
	cases := map[float64]int64{
		0:         0,
		10.5:      1050,
		1.25:      125,
		0.1:       10,
		651438.55: 65143855,
		-2.5:      -250,
	}
	for amount, want := range cases {
		if got := MinorUnits(amount); got != want {
			t.Errorf("MinorUnits(%v) = %d, want %d", amount, got, want)
		}
	}
}

func TestInspectFixture(t *testing.T) {
	report, err := Inspect(fixture(t))
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}

	if report.Total != 10 {
		t.Errorf("Total = %d, want 10", report.Total)
	}
	if report.Collections["catalog"].Count != 2 {
		t.Errorf("catalog count = %d, want 2", report.Collections["catalog"].Count)
	}
	if !report.Collections["catalog"].HashOK {
		t.Error("catalog hash mismatch; the fixture manifest must match its files")
	}

	var stale bool
	for _, issue := range report.Issues {
		if strings.Contains(issue, "sku_index") && strings.Contains(issue, "1/2") {
			stale = true
		}
	}
	if !stale {
		t.Errorf("Inspect did not flag the stale sku_index entry; issues: %v", report.Issues)
	}
}

func testPool(t *testing.T) (*pgxpool.Pool, uuid.UUID) {
	t.Helper()
	dsn := testdb.DSN(t)

	ctx := context.Background()
	if err := db.MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatalf("reset database: %v", err)
	}

	tenantID := uuid.MustParse(fixtureTenantID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, tenantID); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenantID); err != nil {
		t.Fatalf("seed tenant state: %v", err)
	}

	return pool, tenantID
}

func TestApplyIsIdempotent(t *testing.T) {
	pool, tenantID := testPool(t)
	snapshot := fixture(t)
	ctx := context.Background()

	first, err := Apply(ctx, pool, tenantID, snapshot, false)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if first.Products != 2 || first.Invoices != 1 || first.Lines != 1 {
		t.Fatalf("unexpected first apply: %+v", first)
	}
	if first.Settings != 2 {
		t.Errorf("Settings = %d, want storefront + billing", first.Settings)
	}
	if first.Images != 2 {
		t.Errorf("Images = %d, want primary + gallery", first.Images)
	}

	second, err := Apply(ctx, pool, tenantID, snapshot, false)
	if err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	if second.Products != first.Products || second.Invoices != first.Invoices || second.Lines != first.Lines {
		t.Errorf("second apply changed counts: %+v vs %+v", second, first)
	}

	var products, invoices, lines int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE tenant_id = $1`, tenantID).Scan(&products); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invoices WHERE tenant_id = $1`, tenantID).Scan(&invoices); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invoice_lines WHERE tenant_id = $1`, tenantID).Scan(&lines); err != nil {
		t.Fatal(err)
	}
	if products != 2 || invoices != 1 || lines != 1 {
		t.Fatalf("row counts after two applies = products %d, invoices %d, lines %d", products, invoices, lines)
	}

	var productID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE tenant_id = $1 AND sku = 'TEST-1'`, tenantID).Scan(&productID); err != nil {
		t.Fatal(err)
	}
	expectedUUID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	if productID != expectedUUID {
		t.Fatalf("productID = %s, want %s (UUID preserved)", productID, expectedUUID)
	}
}

func TestApplyPreservesAnIssuedSlugOnReapply(t *testing.T) {
	pool, tenantID := testPool(t)
	snapshot := fixture(t)
	ctx := context.Background()

	if _, err := Apply(ctx, pool, tenantID, snapshot, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE products SET slug = 'test-1-renamed'
		 WHERE tenant_id = $1 AND sku = 'TEST-1'`, tenantID); err != nil {
		t.Fatalf("rename slug: %v", err)
	}

	if _, err := Apply(ctx, pool, tenantID, snapshot, false); err != nil {
		t.Fatalf("re-Apply: %v", err)
	}

	var slug string
	if err := pool.QueryRow(ctx, `
		SELECT slug FROM products WHERE tenant_id = $1 AND sku = 'TEST-1'`,
		tenantID).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if slug != "test-1-renamed" {
		t.Fatalf("slug = %q, want the issued value preserved", slug)
	}

	var aliasOwner uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT product_id FROM product_slug_aliases
		 WHERE tenant_id = $1 AND slug = 'producto-uno'`, tenantID).Scan(&aliasOwner); err != nil {
		t.Fatalf("old slug was not recorded as an alias: %v", err)
	}
}

func TestApplyNormalizesAndAliasesRawSlug(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	records := []Record{
		{
			"$id": "44444444-4444-4444-8444-444444444444", "sku": "SLUG-A",
			"name": "ÑANDÚ PRO", "slug": "ÑANDÚ PRO", "quantity": 1,
		},
		{
			"$id": "55555555-5555-4555-8555-555555555555", "sku": "SLUG-B",
			"name": "Sin Slug", "quantity": 1,
		},
	}
	result := &ApplyResult{}
	ids, err := applyProducts(ctx, tx, tenantID, records, map[string]uuid.UUID{}, result)
	if err != nil {
		t.Fatalf("applyProducts: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var slug string
	if err := pool.QueryRow(ctx, `
		SELECT slug FROM products WHERE tenant_id = $1 AND sku = 'SLUG-A'`,
		tenantID).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if slug != "nandu-pro" {
		t.Fatalf("normalized slug = %q", slug)
	}
	var aliasOwner uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT product_id FROM product_slug_aliases
		 WHERE tenant_id = $1 AND slug = 'ÑANDÚ PRO'`, tenantID).Scan(&aliasOwner); err != nil {
		t.Fatalf("raw slug alias: %v", err)
	}
	if aliasOwner != ids["44444444-4444-4444-8444-444444444444"] {
		t.Fatalf("alias owner = %s", aliasOwner)
	}

	if err := pool.QueryRow(ctx, `
		SELECT slug FROM products WHERE tenant_id = $1 AND sku = 'SLUG-B'`,
		tenantID).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if slug != "sin-slug" {
		t.Fatalf("generated slug = %q", slug)
	}
}

func TestApplyPreservesUUIDAndEnrichedFields(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()

	// Seed a category with uppercase name "CONTROLES"
	catID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO categories (id, tenant_id, slug, name, sort_order)
		VALUES ($1, $2, 'controles', 'CONTROLES', 1)`,
		catID, tenantID); err != nil {
		t.Fatalf("seed category: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	categories, err := categoryIndex(ctx, tx, tenantID)
	if err != nil {
		t.Fatalf("categoryIndex: %v", err)
	}

	rawProduct := Record{
		"$id":          "33333333-3333-4333-8333-333333333333",
		"sku":          "ENRICHED-1",
		"name":         "Enriched Item",
		"category":     "controles", // case-variation match against CONTROLES
		"quantity":     5,
		"price":        25.0,
		"priceBcv":     25.0,
		"priceUsdt":    25.0,
		"availability": "disponible",
		"warrantyDays": 90,
		"entryDate":    "2026-11-01",
		"condition":    map[string]any{"state": "como-nuevo", "batteryHealth": 98},
		"facts":        map[string]any{"color": "midnight blue"},
		"listing":      map[string]any{"title": "Rich Title"},
		"imageAdjustments": map[string]any{
			"1AbCdEfGhIjKlMnOpQrStUvWxYz": map[string]any{
				"crop":    map[string]any{"x": 0.1, "y": 0.2, "w": 0.5, "h": 0.6},
				"filters": map[string]any{"brightness": 110.0, "contrast": 95.0, "saturation": 120.0},
			},
		},
		"imageUrl": "https://example.com/item.jpg",
		"media": []any{
			map[string]any{"type": "video", "url": "https://example.com/video.mp4"},
		},
	}

	res := &ApplyResult{}
	ids, err := applyProducts(ctx, tx, tenantID, []Record{rawProduct}, categories, res)
	if err != nil {
		t.Fatalf("applyProducts: %v", err)
	}
	if res.Products != 1 {
		t.Fatalf("res.Products = %d, want 1", res.Products)
	}

	imgCount, err := applyImages(ctx, tx, tenantID, []Record{rawProduct}, ids)
	if err != nil {
		t.Fatalf("applyImages: %v", err)
	}
	if imgCount != 2 {
		t.Fatalf("imgCount = %d, want 2 (imageUrl + video)", imgCount)
	}

	var productID uuid.UUID
	var resolvedCatID *uuid.UUID
	var availability, entryDate string
	var warrantyDays int
	var adjustments []byte
	if err := tx.QueryRow(ctx, `
		SELECT id, category_id, availability, warranty_days, entry_date,
		       COALESCE(image_adjustments, '{}'::jsonb)
		  FROM products
		 WHERE tenant_id = $1 AND sku = 'ENRICHED-1'`, tenantID).Scan(
		&productID, &resolvedCatID, &availability, &warrantyDays, &entryDate, &adjustments,
	); err != nil {
		t.Fatalf("scan product: %v", err)
	}

	expectedUUID := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	if productID != expectedUUID {
		t.Errorf("productID = %s, want %s (UUID preserved)", productID, expectedUUID)
	}
	if resolvedCatID == nil || *resolvedCatID != catID {
		t.Errorf("resolvedCatID = %v, want %s", resolvedCatID, catID)
	}
	if availability != "disponible" {
		t.Errorf("availability = %q, want disponible", availability)
	}
	if warrantyDays != 90 {
		t.Errorf("warrantyDays = %d, want 90", warrantyDays)
	}
	if entryDate != "2026-11-01" {
		t.Errorf("entryDate = %q, want 2026-11-01", entryDate)
	}
	var decodedAdjustments map[string]any
	if err := json.Unmarshal(adjustments, &decodedAdjustments); err != nil {
		t.Fatalf("decode image_adjustments: %v", err)
	}
	if _, ok := decodedAdjustments["1AbCdEfGhIjKlMnOpQrStUvWxYz"]; !ok {
		t.Errorf("image_adjustments = %s, want the seeded crop", adjustments)
	}
}

func TestApplyImportsAliasesAndHistoricalReferences(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()

	snapshot := copySnapshot(t, func(dir string) {
		aliases := strings.Join([]string{
			`{"$id":"OLD-TEST-1","$path":"sku_aliases/OLD-TEST-1","productId":"11111111-1111-4111-8111-111111111111","sku":"TEST-1","kind":"sku","renamedAt":"2026-10-15T10:00:00.000Z"}`,
			`{"$id":"old-slug","$path":"sku_aliases/old-slug","productId":"11111111-1111-4111-8111-111111111111","sku":"TEST-1","kind":"slug","renamedAt":"2026-10-16T10:00:00.000Z"}`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "sku_aliases.ndjson"), []byte(aliases), 0o600); err != nil {
			t.Fatalf("write sku_aliases: %v", err)
		}

		pricePath := filepath.Join(dir, "price_changes.ndjson")
		extraPrice := `{"$id":"fc-legacy-only","$path":"price_changes/fc-legacy-only","sku":"LEGACY-ONLY","before":{"priceUsdt":1},"after":{"priceUsdt":2},"actor":"admin","at":"2026-10-22T10:00:00.000Z"}`
		raw, err := os.ReadFile(pricePath) //nolint:gosec // path is inside the test temp directory.
		if err != nil {
			t.Fatalf("read price_changes: %v", err)
		}
		if err := os.WriteFile(pricePath, append(raw, []byte(extraPrice+"\n")...), 0o600); err != nil { //nolint:gosec // path is inside the test temp directory.
			t.Fatalf("write price_changes: %v", err)
		}
	})

	result, err := Apply(ctx, pool, tenantID, snapshot, false)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if result.Aliases != 2 || result.PriceChanges != 2 {
		t.Fatalf("aliases/price changes = %d/%d, want 2/2", result.Aliases, result.PriceChanges)
	}

	var productID uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT product_id FROM sku_aliases
		 WHERE tenant_id = $1 AND alias_sku = 'OLD-TEST-1' AND kind = 'sku'`,
		tenantID).Scan(&productID); err != nil {
		t.Fatalf("read sku alias: %v", err)
	}
	if productID != uuid.MustParse("11111111-1111-4111-8111-111111111111") {
		t.Fatalf("alias product = %s", productID)
	}
	if err := pool.QueryRow(ctx, `
		SELECT product_id FROM product_slug_aliases
		 WHERE tenant_id = $1 AND slug = 'old-slug'`, tenantID).Scan(&productID); err != nil {
		t.Fatalf("read slug alias: %v", err)
	}

	var status string
	if err := pool.QueryRow(ctx, `
		SELECT status FROM products
		 WHERE tenant_id = $1 AND sku = 'LEGACY-ONLY' AND legacy_id IS NULL`, tenantID).Scan(&status); err != nil {
		t.Fatalf("read placeholder: %v", err)
	}
	if status != "retired" {
		t.Fatalf("placeholder status = %q, want retired", status)
	}

	report, err := Verify(ctx, pool, tenantID, snapshot)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !report.OK {
		for _, check := range report.Checks {
			if !check.OK {
				t.Errorf("%s: expected %s, got %s", check.Name, check.Expected, check.Actual)
			}
		}
		t.Fatal("verification failed")
	}
}

func TestApplyDryRunRollsBack(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()

	if _, err := Apply(ctx, pool, tenantID, fixture(t), true); err != nil {
		t.Fatalf("dry run: %v", err)
	}

	var products int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE tenant_id = $1`, tenantID).Scan(&products); err != nil {
		t.Fatal(err)
	}
	if products != 0 {
		t.Fatalf("dry run left %d products behind", products)
	}
}

func TestVerifyPassesAfterApply(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()
	snapshot := fixture(t)

	if _, err := Apply(ctx, pool, tenantID, snapshot, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	report, err := Verify(ctx, pool, tenantID, snapshot)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !report.OK {
		for _, check := range report.Checks {
			if !check.OK {
				t.Errorf("%s: expected %s, got %s", check.Name, check.Expected, check.Actual)
			}
		}
		t.Fatal("verification failed")
	}
}

func TestVerifyDetectsDrift(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()
	snapshot := fixture(t)

	if _, err := Apply(ctx, pool, tenantID, snapshot, false); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE products SET quantity = 99 WHERE tenant_id = $1 AND sku = 'TEST-1'`, tenantID); err != nil {
		t.Fatal(err)
	}

	report, err := Verify(ctx, pool, tenantID, snapshot)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if report.OK {
		t.Fatal("Verify passed after a quantity drift")
	}

	var found bool
	for _, check := range report.Checks {
		if check.Name == "product quantity" && !check.OK {
			found = true
		}
	}
	if !found {
		t.Fatalf("Verify did not report the quantity drift: %+v", report.Checks)
	}
}

func copySnapshot(t *testing.T, mutate func(dir string)) *Snapshot {
	t.Helper()
	src := "testdata/snapshot"
	dst := t.TempDir()

	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(src, entry.Name())) //nolint:gosec // test fixture under testdata.
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(dst, entry.Name()), raw, 0o600); err != nil { //nolint:gosec // dst is a test temp directory.
			t.Fatalf("write %s: %v", entry.Name(), err)
		}
	}

	mutate(dst)

	snapshot, err := OpenSnapshot(dst)
	if err != nil {
		t.Fatalf("OpenSnapshot copy: %v", err)
	}
	return snapshot
}

func TestDeltaRetiresVanishedProductsAndRestoresThem(t *testing.T) {
	pool, tenantID := testPool(t)
	ctx := context.Background()

	if _, err := Apply(ctx, pool, tenantID, fixture(t), false); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// A newer snapshot where TEST-2 vanished and TEST-1 changed price.
	smaller := copySnapshot(t, func(dir string) {
		path := filepath.Join(dir, "catalog.ndjson")
		raw, err := os.ReadFile(path) //nolint:gosec // path is inside the test temp directory.
		if err != nil {
			t.Fatalf("read catalog: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		updated := strings.Replace(lines[0], `"price":10.5`, `"price":12.5`, 1)
		if err := os.WriteFile(path, []byte(updated+"\n"), 0o600); err != nil { //nolint:gosec // path is inside the test temp directory.
			t.Fatalf("write catalog: %v", err)
		}
	})

	delta, err := Delta(ctx, pool, tenantID, smaller)
	if err != nil {
		t.Fatalf("Delta: %v", err)
	}
	if delta.Missing != 1 {
		t.Errorf("Missing = %d, want 1", delta.Missing)
	}

	var status string
	if err := pool.QueryRow(ctx, `
		SELECT status FROM products WHERE tenant_id = $1 AND sku = 'TEST-2'`, tenantID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "missing_from_source" {
		t.Errorf("TEST-2 status = %q, want missing_from_source", status)
	}

	var price int64
	if err := pool.QueryRow(ctx, `
		SELECT price_ves_minor FROM products WHERE tenant_id = $1 AND sku = 'TEST-1'`, tenantID).Scan(&price); err != nil {
		t.Fatal(err)
	}
	if price != 1250 {
		t.Errorf("TEST-1 price = %d, want 1250", price)
	}

	restored, err := Delta(ctx, pool, tenantID, fixture(t))
	if err != nil {
		t.Fatalf("restore Delta: %v", err)
	}
	if restored.Restored != 1 {
		t.Errorf("Restored = %d, want 1", restored.Restored)
	}

	if err := pool.QueryRow(ctx, `
		SELECT status FROM products WHERE tenant_id = $1 AND sku = 'TEST-2'`, tenantID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "active" {
		t.Errorf("TEST-2 status after restore = %q, want active", status)
	}
}
