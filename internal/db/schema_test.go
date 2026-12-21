package db

import (
	"context"
	"strings"
	"testing"
)

// globalTables live outside tenant scoping: the tenant registry itself and the
// migration audit trail.
var globalTables = map[string]bool{
	"tenants":           true,
	"migration_runs":    true,
	"schema_migrations": true,
}

func listTables(t *testing.T, d *DB) []string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), `
		SELECT c.relname
		  FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = 'public'
		   AND c.relkind = 'r'
		 ORDER BY c.relname`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table: %v", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}
	return tables
}

func TestEveryTenantTableHasTenantID(t *testing.T) {
	d := migratedDB(t)

	for _, table := range listTables(t, d) {
		if globalTables[table] {
			continue
		}

		var exists bool
		err := d.Pool.QueryRow(context.Background(), `
			SELECT EXISTS (
				SELECT 1
				  FROM information_schema.columns
				 WHERE table_schema = 'public'
				   AND table_name = $1
				   AND column_name = 'tenant_id'
			)`, table).Scan(&exists)
		if err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if !exists {
			t.Errorf("table %q has no tenant_id column", table)
		}
	}
}

func TestEveryTenantTableHasTenantLeadingIndex(t *testing.T) {
	d := migratedDB(t)

	for _, table := range listTables(t, d) {
		if globalTables[table] {
			continue
		}

		rows, err := d.Pool.Query(context.Background(), `
			SELECT indexdef
			  FROM pg_indexes
			 WHERE schemaname = 'public'
			   AND tablename = $1`, table)
		if err != nil {
			t.Fatalf("list indexes for %s: %v", table, err)
		}

		found := false
		for rows.Next() {
			var def string
			if err := rows.Scan(&def); err != nil {
				t.Fatalf("scan index for %s: %v", table, err)
			}
			if strings.Contains(def, "(tenant_id") {
				found = true
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate indexes for %s: %v", table, err)
		}
		rows.Close()

		if !found {
			t.Errorf("table %q has no index leading with tenant_id", table)
		}
	}
}

func TestNoForeignKeyCascades(t *testing.T) {
	d := migratedDB(t)

	rows, err := d.Pool.Query(context.Background(), `
		SELECT conrelid::regclass::text, confrelid::regclass::text
		  FROM pg_constraint
		 WHERE contype = 'f'
		   AND confdeltype = 'c'`)
	if err != nil {
		t.Fatalf("list cascading foreign keys: %v", err)
	}
	defer rows.Close()

	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			t.Fatalf("scan cascade: %v", err)
		}
		t.Errorf("foreign key %s -> %s cascades on delete; history must be retained", child, parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cascades: %v", err)
	}
}

func TestCatalogVersionBumpsOnProductWrite(t *testing.T) {
	d := migratedDB(t)
	ctx := context.Background()

	const tenantID = "00000000-0000-0000-0000-000000000001"

	// The test database is shared with packages that truncate tenants; make the
	// fixture self-contained instead of relying on the seed migration.
	if _, err := d.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')
		ON CONFLICT (id) DO NOTHING`, tenantID); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := d.Pool.Exec(ctx, `
		INSERT INTO tenant_state (tenant_id) VALUES ($1)
		ON CONFLICT (tenant_id) DO NOTHING`, tenantID); err != nil {
		t.Fatalf("seed tenant state: %v", err)
	}

	var before int64
	if err := d.Pool.QueryRow(ctx,
		`SELECT catalog_version FROM tenant_state WHERE tenant_id = $1`, tenantID).Scan(&before); err != nil {
		t.Fatalf("read catalog_version: %v", err)
	}

	_, err := d.Pool.Exec(ctx, `
		INSERT INTO products (id, tenant_id, sku, name)
		VALUES (gen_random_uuid(), $1, 'TEST-VERSION-BUMP', 'Version bump probe')`, tenantID)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}

	var after int64
	if err := d.Pool.QueryRow(ctx,
		`SELECT catalog_version FROM tenant_state WHERE tenant_id = $1`, tenantID).Scan(&after); err != nil {
		t.Fatalf("read catalog_version: %v", err)
	}

	if after != before+1 {
		t.Fatalf("catalog_version = %d, want %d", after, before+1)
	}

	if _, err := d.Pool.Exec(ctx,
		`DELETE FROM products WHERE tenant_id = $1 AND sku = 'TEST-VERSION-BUMP'`, tenantID); err != nil {
		t.Fatalf("cleanup product: %v", err)
	}
}
