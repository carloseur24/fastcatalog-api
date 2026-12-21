package stock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/stock"
)

func TestAdjustAndListMovements(t *testing.T) {
	svc, pool, tenant, product := testPool(t)
	ctx := context.Background()

	before, after, err := svc.Adjust(ctx, pool, tenant, product, 4, "test", nil)
	if err != nil {
		t.Fatalf("Adjust: %v", err)
	}
	if before != 0 || after != 4 {
		t.Fatalf("before/after = %d/%d", before, after)
	}
	if _, _, err := svc.Adjust(ctx, pool, tenant, uuid.New(), 1, "test", nil); !errors.Is(err, stock.ErrProductNotFound) {
		t.Fatalf("missing product err = %v, want ErrProductNotFound", err)
	}
	if _, _, err := svc.Adjust(ctx, pool, tenant, product, 0, "test", nil); err == nil {
		t.Fatal("zero delta was accepted")
	}

	page, err := svc.ListMovements(ctx, pool, tenant, stock.ListMovementsFilter{SKU: "TEST-1", Limit: 1})
	if err != nil {
		t.Fatalf("ListMovements: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].SKU != "TEST-1" {
		t.Fatalf("page = %+v", page)
	}

	_, _, err = svc.Adjust(ctx, pool, tenant, product, 1, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	all, err := svc.ListMovements(ctx, pool, tenant, stock.ListMovementsFilter{SKU: "TEST-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Items) != 2 {
		t.Fatalf("movements = %d, want 2", len(all.Items))
	}
	first, err := svc.ListMovements(ctx, pool, tenant, stock.ListMovementsFilter{SKU: "TEST-1", Limit: 1})
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first page next cursor = %q err=%v", first.NextCursor, err)
	}
	second, err := svc.ListMovements(ctx, pool, tenant, stock.ListMovementsFilter{
		SKU: "TEST-1", Cursor: first.NextCursor, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 || second.Items[0].ID == first.Items[0].ID {
		t.Fatalf("second page = %+v", second)
	}

	from := time.Now().Add(time.Hour)
	future, err := svc.ListMovements(ctx, pool, tenant, stock.ListMovementsFilter{From: from})
	if err != nil {
		t.Fatal(err)
	}
	if len(future.Items) != 0 {
		t.Fatalf("future filter returned %d rows", len(future.Items))
	}
}

func TestCountDriftAndReconcile(t *testing.T) {
	svc, pool, tenant, product := testPool(t)
	ctx := context.Background()

	if _, _, err := svc.Adjust(ctx, pool, tenant, product, 3, "test", nil); err != nil {
		t.Fatal(err)
	}
	count, err := svc.CountDrift(ctx, pool, tenant)
	if err != nil || count != 0 {
		t.Fatalf("CountDrift = %d, %v", count, err)
	}
	reconciled, err := svc.Reconcile(ctx, pool, tenant)
	if err != nil || len(reconciled) != 0 {
		t.Fatalf("Reconcile = %+v, %v", reconciled, err)
	}

	if _, err := pool.Exec(ctx,
		`UPDATE products SET quantity = 99 WHERE tenant_id = $1 AND id = $2`, tenant, product); err != nil {
		t.Fatal(err)
	}
	count, err = svc.CountDrift(ctx, pool, tenant)
	if err != nil || count != 1 {
		t.Fatalf("CountDrift = %d, %v", count, err)
	}
	reconciled, err = svc.Reconcile(ctx, pool, tenant)
	if err != nil || len(reconciled) != 1 {
		t.Fatalf("Reconcile = %+v, %v", reconciled, err)
	}
	if reconciled[0].SKU != "TEST-1" || reconciled[0].Projected != 99 || reconciled[0].Ledger != 3 {
		t.Fatalf("drift = %+v", reconciled[0])
	}
}
