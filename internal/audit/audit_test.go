package audit_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/platform/reqctx"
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
		`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Audit')`, tenant, "audit-"+tenant.String()[:8]); err != nil {
		t.Fatal(err)
	}
	return database.Pool, tenant
}

func TestRecordAndList(t *testing.T) {
	pool, tenant := setup(t)
	ctx := context.Background()
	ctx = reqctx.With(ctx, reqctx.Info{RequestID: "req-audit", IP: "203.0.113.9"})

	entityID := uuid.New()
	for i := 0; i < 3; i++ {
		if err := audit.Record(ctx, pool, audit.Entry{
			TenantID: tenant, Action: "test.action", Entity: "test",
			EntityID: &entityID,
			Before:   map[string]int{"n": i},
			After:    map[string]int{"n": i + 1},
		}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	if err := audit.Record(ctx, pool, audit.Entry{
		TenantID: tenant, Action: "other.action", Entity: "other",
	}); err != nil {
		t.Fatalf("Record other: %v", err)
	}

	page, err := audit.List(ctx, pool, tenant, audit.ListFilter{Action: "test.action", Limit: 2})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("first page = %+v", page)
	}
	if !strings.HasPrefix(page.Items[0].IP, "203.0.113.9") {
		t.Errorf("IP = %q", page.Items[0].IP)
	}
	if len(page.Items[0].Before) == 0 || len(page.Items[0].After) == 0 {
		t.Error("before/after snapshots are missing")
	}

	next, err := audit.List(ctx, pool, tenant, audit.ListFilter{Action: "test.action", Cursor: page.NextCursor, Limit: 2})
	if err != nil {
		t.Fatalf("List next: %v", err)
	}
	if len(next.Items) != 1 {
		t.Fatalf("second page = %+v", next)
	}

	entityPage, err := audit.List(ctx, pool, tenant, audit.ListFilter{Entity: "other"})
	if err != nil {
		t.Fatalf("List by entity: %v", err)
	}
	if len(entityPage.Items) != 1 {
		t.Fatalf("entity page = %+v", entityPage)
	}
}

func TestRecordRejectsBadValues(t *testing.T) {
	pool, tenant := setup(t)
	ctx := context.Background()

	if err := audit.Record(ctx, pool, audit.Entry{}); err == nil {
		t.Fatal("Record accepted an empty tenant")
	}
	if err := audit.Record(ctx, pool, audit.Entry{
		TenantID: tenant, Action: "bad", Entity: "test", After: make(chan int),
	}); err == nil {
		t.Fatal("Record accepted an unencodable value")
	}
}
