package billing_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestClientCRUDAndPagination(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	if _, err := f.service.CreateClient(ctx, f.tenantID, ClientInput{Name: ""}, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty name err = %v", err)
	}

	first, err := f.service.CreateClient(ctx, f.tenantID, ClientInput{IDNumber: "V-1", Name: "Ana"}, nil)
	if err != nil {
		t.Fatalf("CreateClient: %v", err)
	}
	if first.Name != "Ana" || first.ID == uuid.Nil {
		t.Fatalf("client = %+v", first)
	}
	if _, err := f.service.CreateClient(ctx, f.tenantID, ClientInput{IDNumber: "V-1", Name: "Duplicada"}, nil); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate err = %v", err)
	}

	if _, err := f.service.CreateClient(ctx, f.tenantID, ClientInput{IDNumber: "V-2", Name: "Bruno"}, nil); err != nil {
		t.Fatal(err)
	}
	page, err := f.service.ListClients(ctx, f.tenantID, ListClientsFilter{Limit: 1})
	if err != nil {
		t.Fatalf("ListClients: %v", err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("page = %+v", page)
	}
	next, err := f.service.ListClients(ctx, f.tenantID, ListClientsFilter{Cursor: page.NextCursor, Limit: 1})
	if err != nil || len(next.Items) != 1 {
		t.Fatalf("next page = %+v err=%v", next, err)
	}

	got, err := f.service.GetClient(ctx, f.tenantID, first.ID)
	if err != nil || got.Name != "Ana" {
		t.Fatalf("GetClient = %+v err=%v", got, err)
	}
	phone := "555"
	patched, err := f.service.PatchClient(ctx, f.tenantID, first.ID, ClientPatch{Phone: &phone}, nil)
	if err != nil || patched.Phone != "555" {
		t.Fatalf("PatchClient = %+v err=%v", patched, err)
	}
	put, err := f.service.PutClient(ctx, f.tenantID, uuid.New(), ClientInput{Name: "Puteado"}, nil)
	if err != nil || put.Name != "Puteado" {
		t.Fatalf("PutClient = %+v err=%v", put, err)
	}
	if _, err := f.service.GetClient(ctx, f.tenantID, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing client err = %v", err)
	}
	if _, err := f.service.PatchClient(ctx, f.tenantID, uuid.New(), ClientPatch{}, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("patch missing err = %v", err)
	}
}

func TestInvoiceListFiltersAndPagination(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	for i, key := range []string{"i-1", "i-2", "i-3"} {
		if _, err := f.service.Create(ctx, f.tenantID, CreateInput{
			Items: item(1), IdempotencyKey: key,
			IssuedAt: time.Now().Add(time.Duration(i) * time.Minute).UTC(),
		}); err != nil {
			t.Fatalf("Create %s: %v", key, err)
		}
	}

	page, err := f.service.ListInvoices(ctx, f.tenantID, ListInvoicesFilter{Limit: 2})
	if err != nil {
		t.Fatalf("ListInvoices: %v", err)
	}
	if len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("page = %+v", page)
	}
	next, err := f.service.ListInvoices(ctx, f.tenantID, ListInvoicesFilter{Cursor: page.NextCursor, Limit: 2})
	if err != nil || len(next.Items) != 1 {
		t.Fatalf("next page = %+v err=%v", next, err)
	}

	issued, err := f.service.ListInvoices(ctx, f.tenantID, ListInvoicesFilter{Status: "issued"})
	if err != nil || len(issued.Items) != 3 {
		t.Fatalf("status filter = %+v err=%v", issued, err)
	}
	future, err := f.service.ListInvoices(ctx, f.tenantID, ListInvoicesFilter{From: time.Now().Add(time.Hour)})
	if err != nil || len(future.Items) != 0 {
		t.Fatalf("date filter = %+v err=%v", future, err)
	}
	if _, err := f.service.Get(ctx, f.tenantID, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing invoice err = %v", err)
	}
}

func TestNextFolioLeaseAndReclaim(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	next, err := f.service.NextFolio(ctx, f.tenantID)
	if err != nil || next != 1 {
		t.Fatalf("NextFolio = %d, %v", next, err)
	}

	start, end, err := f.service.Lease(ctx, f.tenantID, f.deviceID, 5)
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if start != 1 || end != 5 {
		t.Fatalf("range = %d..%d", start, end)
	}

	if _, err := f.pool.Exec(ctx, `
		UPDATE folio_ranges SET expires_at = now() - interval '1 minute'
		 WHERE tenant_id = $1 AND device_id = $2`, f.tenantID, f.deviceID); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := f.service.ReclaimExpired(ctx, f.tenantID)
	if err != nil || reclaimed != 1 {
		t.Fatalf("ReclaimExpired = %d, %v", reclaimed, err)
	}
	again, err := f.service.ReclaimExpired(ctx, f.tenantID)
	if err != nil || again != 0 {
		t.Fatalf("second ReclaimExpired = %d, %v", again, err)
	}
}
