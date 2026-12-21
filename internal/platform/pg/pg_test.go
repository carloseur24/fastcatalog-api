package pg_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

const tenantID = "00000000-0000-0000-0000-000000000001"

func pool(t *testing.T) *db.DB {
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
	return database
}

func TestWithTenantSetsSessionTenant(t *testing.T) {
	database := pool(t)
	tenant := uuid.MustParse(tenantID)

	var got string
	err := platformpg.WithTenant(context.Background(), database.Pool, tenant,
		func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT current_setting('app.tenant_id')").Scan(&got)
		})
	if err != nil {
		t.Fatalf("WithTenant: %v", err)
	}
	if got != tenant.String() {
		t.Fatalf("app.tenant_id = %q, want %q", got, tenant)
	}
}

func TestWithTenantRollsBackOnError(t *testing.T) {
	database := pool(t)
	tenant := uuid.MustParse(tenantID)
	id := uuid.New()
	wantErr := errors.New("stop")

	err := platformpg.WithTenant(context.Background(), database.Pool, tenant,
		func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				INSERT INTO categories (id, tenant_id, slug, name, sort_order)
				VALUES ($1, $2, $3, $4, 0)`,
				id, tenant, "rollback-"+id.String()[:8], "Rollback"); err != nil {
				return err
			}
			return wantErr
		})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want the sentinel", err)
	}

	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM categories WHERE id = $1`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rollback left %d rows behind", count)
	}
}

func TestNullString(t *testing.T) {
	if got := platformpg.NullString(""); got != nil {
		t.Errorf("NullString(\"\") = %v, want nil", got)
	}
	if got := platformpg.NullString("value"); got != "value" {
		t.Errorf("NullString(value) = %v", got)
	}
}
