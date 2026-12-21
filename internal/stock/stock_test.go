package stock_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

type Movement = stock.Movement
type ListMovementsFilter = stock.ListMovementsFilter
type Drift = stock.Drift

var ErrProductNotFound = stock.ErrProductNotFound

const tenantID = "00000000-0000-0000-0000-000000000001"

func testPool(t *testing.T) (*stock.Service, *pgxpool.Pool, uuid.UUID, uuid.UUID) {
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
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	productID := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO products (id, tenant_id, sku, name, quantity)
		VALUES ($1, $2, 'TEST-1', 'Producto', 0)`, productID, tenant); err != nil {
		t.Fatalf("seed product: %v", err)
	}
	return stock.NewService(stockpostgres.NewRepository()), pool, tenant, productID
}

func apply(t *testing.T, svc *stock.Service, pool *pgxpool.Pool, tenant uuid.UUID, movement Movement) (int, int) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, after, err := svc.Apply(ctx, tx, tenant, movement)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return before, after
}

func TestConcurrentReplayAppliesMovementOnce(t *testing.T) {
	svc, pool, tenant, product := testPool(t)
	ctx := context.Background()

	const workers = 10
	type result struct {
		before, after int
		err           error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := pool.Begin(ctx)
			if err != nil {
				results <- result{err: err}
				return
			}
			before, after, err := svc.Apply(ctx, tx, tenant, Movement{
				ProductID: product, Delta: 5, Reason: "test", ExternalRef: "same-ref",
			})
			if err != nil {
				_ = tx.Rollback(ctx)
				results <- result{err: err}
				return
			}
			if err := tx.Commit(ctx); err != nil {
				results <- result{err: err}
				return
			}
			results <- result{before: before, after: after}
		}()
	}
	wg.Wait()
	close(results)

	for res := range results {
		if res.err != nil {
			t.Fatalf("concurrent apply: %v", res.err)
		}
		if res.before != 0 || res.after != 5 {
			t.Fatalf("replay returned before/after %d/%d, want 0/5", res.before, res.after)
		}
	}

	var quantity, movements int
	if err := pool.QueryRow(ctx, `
		SELECT quantity FROM products WHERE tenant_id = $1 AND id = $2`,
		tenant, product).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM stock_movements
		 WHERE tenant_id = $1 AND external_ref = 'same-ref'`, tenant).Scan(&movements); err != nil {
		t.Fatal(err)
	}
	if quantity != 5 || movements != 1 {
		t.Fatalf("quantity/movements = %d/%d, want 5/1", quantity, movements)
	}
}

func TestLedgerMatchesProjection(t *testing.T) {
	svc, pool, tenant, product := testPool(t)

	steps := []struct {
		delta int
		ref   string
	}{
		{5, "a"}, {-2, "b"}, {1, "c"}, {-3, "d"},
	}
	want := 0
	for _, step := range steps {
		before, after := apply(t, svc, pool, tenant, Movement{
			ProductID: product, Delta: step.delta, Reason: "test", ExternalRef: step.ref,
		})
		want += step.delta
		if before != want-step.delta || after != want {
			t.Fatalf("step %s: before=%d after=%d, want %d/%d", step.ref, before, after, want-step.delta, want)
		}
	}

	var quantity int
	var ledger int64
	if err := pool.QueryRow(context.Background(), `
		SELECT p.quantity, COALESCE(SUM(m.delta), 0)
		  FROM products p
		  LEFT JOIN stock_movements m ON m.product_id = p.id AND m.tenant_id = p.tenant_id
		 WHERE p.tenant_id = $1 AND p.id = $2
		 GROUP BY p.id, p.quantity`, tenant, product).Scan(&quantity, &ledger); err != nil {
		t.Fatal(err)
	}
	if quantity != want || ledger != int64(want) {
		t.Fatalf("quantity=%d ledger=%d, want %d", quantity, ledger, want)
	}
}

func TestReplayIsIdempotent(t *testing.T) {
	svc, pool, tenant, product := testPool(t)

	apply(t, svc, pool, tenant, Movement{ProductID: product, Delta: 4, Reason: "test", ExternalRef: "same"})
	_, after := apply(t, svc, pool, tenant, Movement{ProductID: product, Delta: 4, Reason: "test", ExternalRef: "same"})

	if after != 4 {
		t.Fatalf("after replay = %d, want 4", after)
	}

	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT count(*) FROM stock_movements WHERE tenant_id = $1 AND external_ref = 'same'`,
		tenant).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("movements with the same ref = %d, want 1", count)
	}
}

func TestReconcileDetectsDrift(t *testing.T) {
	svc, pool, tenant, product := testPool(t)
	apply(t, svc, pool, tenant, Movement{ProductID: product, Delta: 2, Reason: "test", ExternalRef: "x"})

	if _, err := pool.Exec(context.Background(), `
		UPDATE products SET quantity = 99 WHERE tenant_id = $1 AND id = $2`,
		tenant, product); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	drift, err := svc.Reconcile(ctx, tx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if len(drift) != 1 || drift[0].Projected != 99 || drift[0].Ledger != 2 {
		t.Fatalf("drift = %+v", drift)
	}
}
