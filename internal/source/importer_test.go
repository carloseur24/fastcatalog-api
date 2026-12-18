package source

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	productpostgres "github.com/carloseur24/fastcatalog-api/internal/product/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

func testOptions() Options {
	return Options{
		MinRows:  1,
		Importer: product.NewImportService(productpostgres.NewImportWriter()),
	}
}

func TestParseRows(t *testing.T) {
	rows := [][]string{
		{"inventario"}, {"header"}, {"header"}, {"header"}, {"header"}, {"header"}, {"header"},
		{"Tipo", "PS4"},
		{"Juego", "God of War", "3", "Bs 100,50", "90,00", "1,25"},
		{"Equipo", "PlayStation 5", "2", "500,00", "450,00", "6,00"},
	}

	parsed := ParseRows(rows)
	if len(parsed) != 2 {
		t.Fatalf("parsed %d rows, want 2", len(parsed))
	}

	first := parsed[0]
	if first.SKU != "PS4-GOD-OF-WAR" {
		t.Errorf("sku = %q", first.SKU)
	}
	if first.Category != "PS4" || first.ItemType != "juego" {
		t.Errorf("category/kind = %q/%q", first.Category, first.ItemType)
	}
	if first.Quantity != 3 || first.PriceUSD != 1.25 || first.PriceVES != 100.50 {
		t.Errorf("row = %+v", first)
	}
	if parsed[1].SKU != "PS4-PLAYSTATION-5" || parsed[1].ItemType != "equipo" {
		t.Errorf("second = %+v", parsed[1])
	}
}

func TestParseRowsSecondBlock(t *testing.T) {
	rows := [][]string{
		{"h"}, {"h"}, {"h"}, {"h"}, {"h"}, {"h"}, {"h"},
		{"Tipo", "PS4", "", "", "", "", "", "Tipo", "Celulares"},
		{"", "", "", "", "", "", "", "Celular", "iPhone 13", "1", "800", "700", "9,50"},
	}

	parsed := ParseRows(rows)
	if len(parsed) != 1 {
		t.Fatalf("parsed %d rows, want 1", len(parsed))
	}
	if parsed[0].SKU != "CEL-IPHONE-13" || parsed[0].Category != "Celulares" {
		t.Fatalf("row = %+v", parsed[0])
	}
}

func TestParsePrice(t *testing.T) {
	cases := map[string]float64{
		"":                0,
		"Bs 1.234,56":     1234.56,
		"100,50":          100.50,
		"$ 25":            25,
		"1.000":           1000,
		"1234.56":         1234.56,
		"12.50":           12.50,
		"Bs 1.234.567,89": 1234567.89,
	}
	for raw, want := range cases {
		if got := ParsePrice(raw); got != want {
			t.Errorf("ParsePrice(%q) = %v, want %v", raw, got, want)
		}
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
		t.Fatalf("reset: %v", err)
	}
	tenant := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatal(err)
	}
	return pool, tenant
}

func grid(rows ...[]string) [][]string {
	header := make([][]string, 0, 7)
	for i := 0; i < 7; i++ {
		header = append(header, []string{"header"})
	}
	return append(header, rows...)
}

func TestImportCreatesRetiresAndBreaks(t *testing.T) {
	pool, tenant := testPool(t)
	ctx := context.Background()

	first := StaticSource{Rows: grid(
		[]string{"Tipo", "PS4"},
		[]string{"Juego", "God of War", "3", "100", "90", "1,25"},
		[]string{"Juego", "Bloodborne", "1", "80", "70", "1,00"},
	)}
	firstOpts := testOptions()
	firstOpts.MaxDropPct = 90
	result, err := Import(ctx, pool, tenant, first, firstOpts)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.Created != 2 || result.Missing != 0 {
		t.Fatalf("result = %+v", result)
	}

	var quantity int
	if err := pool.QueryRow(ctx, `
		SELECT quantity FROM products WHERE tenant_id = $1 AND sku = 'PS4-GOD-OF-WAR'`,
		tenant).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if quantity != 3 {
		t.Fatalf("quantity = %d, want 3", quantity)
	}

	second := StaticSource{Rows: grid(
		[]string{"Tipo", "PS4"},
		[]string{"Juego", "God of War", "2", "100", "90", "1,25"},
	)}
	secondOpts := testOptions()
	secondOpts.MaxDropPct = 90
	result, err = Import(ctx, pool, tenant, second, secondOpts)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if result.Updated != 1 || result.Missing != 1 {
		t.Fatalf("result = %+v", result)
	}

	var status string
	if err := pool.QueryRow(ctx, `
		SELECT status FROM products WHERE tenant_id = $1 AND sku = 'PS4-BLOODBORNE'`,
		tenant).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "missing_from_source" {
		t.Fatalf("status = %q, want missing_from_source", status)
	}

	if err := pool.QueryRow(ctx, `
		SELECT quantity FROM products WHERE tenant_id = $1 AND sku = 'PS4-GOD-OF-WAR'`,
		tenant).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if quantity != 2 {
		t.Fatalf("quantity after update = %d, want 2", quantity)
	}

	// A truncated read must change nothing.
	before := countProducts(t, pool)
	_, err = Import(ctx, pool, tenant, StaticSource{Rows: nil}, testOptions())
	if !errors.Is(err, ErrBreakerTripped) {
		t.Fatalf("error = %v, want ErrBreakerTripped", err)
	}
	if after := countProducts(t, pool); after != before {
		t.Fatalf("products changed on a tripped breaker: %d -> %d", before, after)
	}
	var breakerRuns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM sync_runs
		 WHERE tenant_id = $1 AND breaker_tripped`, tenant).Scan(&breakerRuns); err != nil {
		t.Fatal(err)
	}
	if breakerRuns == 0 {
		t.Fatal("tripped breaker left no sync_runs row")
	}
}

func TestImportDryRunChangesNothing(t *testing.T) {
	pool, tenant := testPool(t)
	ctx := context.Background()

	src := StaticSource{Rows: grid(
		[]string{"Tipo", "PS4"},
		[]string{"Juego", "God of War", "3", "100", "90", "1,25"},
	)}
	dryRun := testOptions()
	dryRun.DryRun = true
	if _, err := Import(ctx, pool, tenant, src, dryRun); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if count := countProducts(t, pool); count != 0 {
		t.Fatalf("dry run left %d products", count)
	}
}

func countProducts(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM products`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
