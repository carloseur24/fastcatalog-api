package billing_test

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/billing"
	billingpostgres "github.com/carloseur24/fastcatalog-api/internal/billing/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

type CreateInput = billing.CreateInput
type LineInput = billing.LineInput
type Invoice = billing.Invoice
type ClientInput = billing.ClientInput
type ClientPatch = billing.ClientPatch
type ListInvoicesFilter = billing.ListInvoicesFilter
type ListClientsFilter = billing.ListClientsFilter

var (
	ErrNotFound      = billing.ErrNotFound
	ErrInvalidInput  = billing.ErrInvalidInput
	ErrInvalidFolio  = billing.ErrInvalidFolio
	ErrNoFolios      = billing.ErrNoFolios
	ErrAlreadyExists = billing.ErrAlreadyExists
)

const tenantID = "00000000-0000-0000-0000-000000000001"

type fixture struct {
	pool      *pgxpool.Pool
	tenantID  uuid.UUID
	productID uuid.UUID
	deviceID  uuid.UUID
	service   *billing.Service
}

func setup(t *testing.T) fixture {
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
	tenant := uuid.MustParse(tenantID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatal(err)
	}

	product := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO products (id, tenant_id, sku, name, quantity, price_usd_minor)
		VALUES ($1, $2, 'TEST-1', 'Producto', 10, 1000)`, product, tenant); err != nil {
		t.Fatal(err)
	}

	user := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, tenant_id, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'cashier')`, user, tenant, user.String()+"@example.com"); err != nil {
		t.Fatal(err)
	}
	device := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO devices (id, tenant_id, user_id, name)
		VALUES ($1, $2, $3, 'mostrador')`, device, tenant, user); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO folio_ranges (id, tenant_id, device_id, start_folio, end_folio, next_folio, status)
		VALUES ($1, $2, NULL, 1, 9999, 1, 'active')`, uuid.New(), tenant); err != nil {
		t.Fatal(err)
	}

	stockRepo := stockpostgres.NewRepository()
	repo := billingpostgres.NewRepository(pool, stockRepo)
	return fixture{pool: pool, tenantID: tenant, productID: product, deviceID: device, service: billing.NewService(repo)}
}

func item(qty int) []LineInput {
	return []LineInput{{SKU: "TEST-1", Name: "Producto", UnitPriceMinor: 1000, Qty: qty}}
}

func (f fixture) quantity(t *testing.T) int {
	t.Helper()
	var quantity int
	if err := f.pool.QueryRow(context.Background(), `
		SELECT quantity FROM products WHERE tenant_id = $1 AND id = $2`,
		f.tenantID, f.productID).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	return quantity
}

func TestCreateDecrementsStockAndIsIdempotent(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	first, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(2), IdempotencyKey: "key-1", IssuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if first.Folio != 1 || first.Status != "issued" || first.StockStatus != "applied" {
		t.Fatalf("invoice = %+v", first)
	}
	if got := f.quantity(t); got != 8 {
		t.Fatalf("quantity = %d, want 8", got)
	}

	second, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(2), IdempotencyKey: "key-1", IssuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("replay created a new invoice: %s vs %s", second.ID, first.ID)
	}
	if got := f.quantity(t); got != 8 {
		t.Fatalf("quantity after replay = %d, want 8", got)
	}

	var invoices int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM invoices WHERE tenant_id = $1`, f.tenantID).Scan(&invoices); err != nil {
		t.Fatal(err)
	}
	if invoices != 1 {
		t.Fatalf("invoices = %d, want 1", invoices)
	}
}

func TestConcurrentIdempotencyReturnsOneInvoice(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	const workers = 10

	type result struct {
		invoice   *Invoice
		duplicate bool
		err       error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			invoice, duplicate, err := f.service.CreateWithResult(ctx, f.tenantID, CreateInput{
				Items:          item(1),
				IdempotencyKey: "concurrent-key",
				IssuedAt:       time.Now().UTC(),
			})
			results <- result{invoice: invoice, duplicate: duplicate, err: err}
		}()
	}
	wg.Wait()
	close(results)

	var firstID uuid.UUID
	accepted := 0
	for res := range results {
		if res.err != nil {
			t.Fatalf("concurrent create: %v", res.err)
		}
		if firstID == uuid.Nil {
			firstID = res.invoice.ID
		}
		if res.invoice.ID != firstID {
			t.Fatalf("concurrent replay returned a different invoice: %s != %s", res.invoice.ID, firstID)
		}
		if !res.duplicate {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted = %d, want exactly one", accepted)
	}

	var count int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM invoices WHERE tenant_id = $1 AND idempotency_key = 'concurrent-key'`,
		f.tenantID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("invoice rows = %d, want 1", count)
	}
}

func TestInvoiceStoresItsFolioRange(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	invoice, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(1), IdempotencyKey: "range-trace", IssuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	var rangeID uuid.UUID
	if err := f.pool.QueryRow(ctx,
		`SELECT folio_range_id FROM invoices WHERE tenant_id = $1 AND id = $2`,
		f.tenantID, invoice.ID).Scan(&rangeID); err != nil {
		t.Fatal(err)
	}
	if rangeID == uuid.Nil {
		t.Fatal("invoice has no folio_range_id")
	}
	var contains bool
	if err := f.pool.QueryRow(ctx, `
		SELECT $3 BETWEEN start_folio AND end_folio
		  FROM folio_ranges WHERE tenant_id = $1 AND id = $2`,
		f.tenantID, rangeID, invoice.Folio).Scan(&contains); err != nil {
		t.Fatal(err)
	}
	if !contains {
		t.Fatalf("folio %d is outside its stored range %s", invoice.Folio, rangeID)
	}
}

func TestAuditFailureRollsBackInvoice(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	if _, err := f.pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION test_fail_invoice_audit() RETURNS trigger AS $$
		BEGIN
			IF NEW.action = 'invoice.create' THEN
				RAISE EXCEPTION 'audit unavailable';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
		CREATE TRIGGER test_fail_invoice_audit
			BEFORE INSERT ON audit_log
			FOR EACH ROW EXECUTE FUNCTION test_fail_invoice_audit();`); err != nil {
		t.Fatalf("install audit trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(),
			`DROP TRIGGER IF EXISTS test_fail_invoice_audit ON audit_log;
			 DROP FUNCTION IF EXISTS test_fail_invoice_audit();`)
	})

	_, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(1), IdempotencyKey: "audit-failure", IssuedAt: time.Now().UTC(),
	})
	if err == nil {
		t.Fatal("Create succeeded despite the failing audit trigger")
	}
	var count int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM invoices WHERE tenant_id = $1 AND idempotency_key = 'audit-failure'`,
		f.tenantID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invoice survived the audit failure: %d rows", count)
	}
}

func TestInvoiceValidation(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	base := func() CreateInput {
		return CreateInput{Items: item(1), IdempotencyKey: uuid.NewString(), IssuedAt: time.Now().UTC()}
	}

	cases := []struct {
		name   string
		mutate func(*CreateInput)
	}{
		{"no lines", func(in *CreateInput) { in.Items = nil }},
		{"zero quantity", func(in *CreateInput) { in.Items[0].Qty = 0 }},
		{"negative price", func(in *CreateInput) { in.Items[0].UnitPriceMinor = -1 }},
		{"bad currency", func(in *CreateInput) { in.Currency = "EUR" }},
		{"missing key", func(in *CreateInput) { in.IdempotencyKey = "" }},
		{"overflowing line total", func(in *CreateInput) {
			in.Items[0].UnitPriceMinor = math.MaxInt64
			in.Items[0].Qty = 2
		}},
		{"total above maximum", func(in *CreateInput) {
			in.Items[0].UnitPriceMinor = 1_000_000_000_00
			in.Items[0].Qty = 2
		}},
	}
	for _, tc := range cases {
		input := base()
		input.Currency = "USD"
		tc.mutate(&input)
		if _, err := f.service.Create(ctx, f.tenantID, input); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", tc.name, err)
		}
	}
}

func TestConcurrentInvoicesGetUniqueFolios(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	const workers = 20
	folios := make(chan int, workers)
	errs := make(chan error, workers)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			invoice, err := f.service.Create(ctx, f.tenantID, CreateInput{
				Items:          item(1),
				IdempotencyKey: uuid.NewString(),
				IssuedAt:       time.Now().UTC(),
			})
			if err != nil {
				errs <- err
				return
			}
			folios <- invoice.Folio
		}()
	}
	wg.Wait()
	close(folios)
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent create: %v", err)
	}

	seen := map[int]bool{}
	for folio := range folios {
		if seen[folio] {
			t.Fatalf("duplicate folio %d", folio)
		}
		seen[folio] = true
	}
	if len(seen) != workers {
		t.Fatalf("folios = %d, want %d", len(seen), workers)
	}
	if got := f.quantity(t); got != 10-workers {
		t.Fatalf("quantity = %d, want %d", got, 10-workers)
	}
}

func TestOversellIsAcceptedAndFlagged(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	// Sell 10 (all stock), then one more.
	if _, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(10), IdempotencyKey: "all", IssuedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	over, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(1), IdempotencyKey: "over", IssuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("oversell: %v", err)
	}
	if !over.Oversold {
		t.Fatal("oversold invoice not flagged")
	}
	if got := f.quantity(t); got != -1 {
		t.Fatalf("quantity = %d, want -1", got)
	}
}

func TestVoidRestoresStockAndIsIdempotent(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	invoice, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Items: item(3), IdempotencyKey: "void-me", IssuedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.quantity(t); got != 7 {
		t.Fatalf("quantity = %d, want 7", got)
	}

	voided, err := f.service.Void(ctx, f.tenantID, invoice.ID, nil)
	if err != nil {
		t.Fatalf("Void: %v", err)
	}
	if voided.Status != "void" {
		t.Fatalf("status = %q, want void", voided.Status)
	}
	if got := f.quantity(t); got != 10 {
		t.Fatalf("quantity after void = %d, want 10", got)
	}

	if _, err := f.service.Void(ctx, f.tenantID, invoice.ID, nil); err != nil {
		t.Fatalf("second void: %v", err)
	}
	if got := f.quantity(t); got != 10 {
		t.Fatalf("quantity after second void = %d, want 10", got)
	}
}

func TestLeaseRangeAndFolioValidation(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	start, end, err := f.service.Lease(ctx, f.tenantID, f.deviceID, 5)
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if start != 1 || end != 5 {
		t.Fatalf("range = %d..%d, want 1..5", start, end)
	}

	if _, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Folio: intPtr(3), DeviceID: &f.deviceID, Items: item(1),
		IdempotencyKey: "in-range", IssuedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("in-range folio rejected: %v", err)
	}

	if _, err := f.service.Create(ctx, f.tenantID, CreateInput{
		Folio: intPtr(99), DeviceID: &f.deviceID, Items: item(1),
		IdempotencyKey: "out-of-range", IssuedAt: time.Now().UTC(),
	}); !errors.Is(err, ErrInvalidFolio) {
		t.Fatalf("out-of-range error = %v, want ErrInvalidFolio", err)
	}
}

func TestDuplicateFolioReturnsInvalidFolio(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	if _, _, err := f.service.Lease(ctx, f.tenantID, f.deviceID, 5); err != nil {
		t.Fatalf("Lease: %v", err)
	}
	first := CreateInput{
		Folio: intPtr(3), DeviceID: &f.deviceID, Items: item(1),
		IdempotencyKey: "folio-first", IssuedAt: time.Now().UTC(),
	}
	if _, err := f.service.Create(ctx, f.tenantID, first); err != nil {
		t.Fatalf("first use of folio: %v", err)
	}
	second := CreateInput{
		Folio: intPtr(3), DeviceID: &f.deviceID, Items: item(1),
		IdempotencyKey: "folio-second", IssuedAt: time.Now().UTC(),
	}
	if _, err := f.service.Create(ctx, f.tenantID, second); !errors.Is(err, ErrInvalidFolio) {
		t.Fatalf("reused folio error = %v, want ErrInvalidFolio", err)
	}
}

func intPtr(value int) *int { return &value }
