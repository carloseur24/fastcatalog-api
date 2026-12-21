package sync

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	billingpostgres "github.com/carloseur24/fastcatalog-api/internal/billing/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

func setup(t *testing.T) (*Service, *pgxpool.Pool, uuid.UUID, auth.Principal) {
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
		`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Sync')`, tenant, "sync-"+tenant.String()[:8]); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO folio_ranges (id, tenant_id, device_id, start_folio, end_folio, next_folio, status)
		VALUES ($1, $2, NULL, 1, 9999, 1, 'active')`, uuid.New(), tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO products (id, tenant_id, sku, name, status, quantity)
		VALUES ($1, $2, 'SKU-1', 'Producto', 'active', 10)`, uuid.New(), tenant); err != nil {
		t.Fatal(err)
	}
	userID := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO users (id, tenant_id, email, name, password_hash, role)
		VALUES ($1, $2, 'sync@example.com', 'Sync', 'x', 'cashier')`, userID, tenant); err != nil {
		t.Fatal(err)
	}
	principal := auth.Principal{UserID: userID, TenantID: tenant, Email: "sync@example.com", Role: auth.RoleCashier}
	stockRepo := stockpostgres.NewRepository()
	billingSvc := billing.NewService(billingpostgres.NewRepository(database.Pool, stockRepo))
	return NewService(billingSvc), database.Pool, tenant, principal
}

func invoiceItem(folio int, key string) Item {
	return Item{
		Action: "invoice",
		Invoice: billing.CreateInput{
			Folio:          intPtr(folio),
			IdempotencyKey: key,
			IssuedAt:       time.Now().UTC(),
			Currency:       "USD",
			Items: []billing.LineInput{
				{SKU: "SKU-1", Name: "Producto", UnitPriceMinor: 100, Qty: 1},
			},
		},
	}
}

func intPtr(value int) *int { return &value }

func TestBatchResultMatrix(t *testing.T) {
	service, pool, tenant, principal := setup(t)
	ctx := context.Background()

	items := []Item{
		invoiceItem(1, "accepted"),
		invoiceItem(1, "accepted"),           // duplicate replay
		invoiceItem(10000, "folio-conflict"), // outside the pool
		invoiceItem(2, "bad-input"),          // mutated below
		{Action: "teleport"},
		{Action: "invoice"},
		{Action: "void"},
	}
	items[3].Invoice.Items[0].Qty = 0
	items[3].Invoice.IdempotencyKey = "bad-input"

	results := service.Batch(ctx, tenant, principal, items)
	if len(results) != len(items) {
		t.Fatalf("results = %d, want %d", len(results), len(items))
	}
	want := []string{"accepted", "duplicate", "folio_conflict", "rejected", "rejected", "rejected", "rejected"}
	for i, status := range want {
		if results[i].Status != status {
			t.Errorf("item %d status = %q, want %q (err=%q)", i, results[i].Status, status, results[i].Error)
		}
	}
	if results[0].InvoiceID == nil || results[1].InvoiceID == nil || *results[0].InvoiceID != *results[1].InvoiceID {
		t.Fatalf("duplicate did not return the original invoice: %+v / %+v", results[0], results[1])
	}

	// Void the accepted invoice, then replay the void.
	void := Item{Action: "void", InvoiceID: results[0].InvoiceID}
	voidResults := service.Batch(ctx, tenant, principal, []Item{void, void})
	if voidResults[0].Status != "accepted" || voidResults[1].Status != "accepted" {
		t.Fatalf("void results = %+v", voidResults)
	}

	var quantity int
	if err := pool.QueryRow(ctx, `
		SELECT quantity FROM products WHERE tenant_id = $1 AND sku = 'SKU-1'`, tenant).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if quantity != 10 {
		t.Fatalf("quantity = %d, want 10 (sale then void)", quantity)
	}
}
