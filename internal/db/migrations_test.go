package db

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestMigrationsUpDownUp proves the schema is reversible. It uses a throwaway
// database so the shared test database is never rolled back underneath other
// tests.
func throwawayDSN(t *testing.T) string {
	t.Helper()
	base := testDSN(t)

	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" {
		t.Skip("TEST_DATABASE_URL must be a postgres:// URL for this test")
	}

	name := "fc_mig_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	admin, err := Open(ctx, base)
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	t.Cleanup(admin.Close)

	if _, err := admin.Pool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Skipf("cannot create a throwaway database (needs CREATEDB): %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = admin.Pool.Exec(cleanupCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", name))
	})

	scratch := *parsed
	scratch.Path = "/" + name
	return scratch.String()
}

func TestMigrationsUpDownUp(t *testing.T) {
	dsn := throwawayDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	if err := MigrateDown(ctx, dsn); err != nil {
		t.Fatalf("MigrateDown: %v", err)
	}
	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp after down: %v", err)
	}

	database, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer database.Close()

	var tenants int
	if err := database.Pool.QueryRow(ctx, `SELECT count(*) FROM tenants`).Scan(&tenants); err != nil {
		t.Fatalf("count tenants: %v", err)
	}
	if tenants != 1 {
		t.Fatalf("tenants = %d, want the seeded tenant only", tenants)
	}
}

func TestProductSlugMigrationDeduplicates(t *testing.T) {
	dsn := throwawayDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	database, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer database.Close()

	// Roll back everything after 0012 so the old non-unique index is in force.
	for {
		var version int64
		if err := database.Pool.QueryRow(ctx,
			`SELECT COALESCE(max(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
			t.Fatalf("read latest migration: %v", err)
		}
		if version < 12 {
			break
		}
		if err := MigrateDown(ctx, dsn); err != nil {
			t.Fatalf("MigrateDown from %d: %v", version, err)
		}
	}

	tenant := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	for i, slug := range []string{"duplicado", "duplicado", "duplicado-2"} {
		if _, err := database.Pool.Exec(ctx, `
			INSERT INTO products (id, tenant_id, sku, name, slug)
			VALUES ($1, $2, $3, $4, $5)`,
			uuid.New(), tenant, fmt.Sprintf("DUP-%d", i), fmt.Sprintf("Duplicado %d", i), slug); err != nil {
			t.Fatalf("insert duplicate %d: %v", i, err)
		}
	}

	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp after duplicates: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `
		SELECT slug FROM products WHERE tenant_id = $1 ORDER BY slug`, tenant)
	if err != nil {
		t.Fatalf("list slugs: %v", err)
	}
	defer rows.Close()

	var slugs []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			t.Fatal(err)
		}
		slugs = append(slugs, slug)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"duplicado", "duplicado-2", "duplicado-3"}
	if fmt.Sprint(slugs) != fmt.Sprint(want) {
		t.Fatalf("slugs = %v, want %v", slugs, want)
	}
}
