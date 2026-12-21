package db

import (
	"context"
	"testing"

	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

// testDSN returns the scratch database URL, skipping when it is not configured.
// Tests never touch a production database: TEST_DATABASE_URL is the only
// source, and the Makefile points it at a throwaway cluster.
func testDSN(t *testing.T) string {
	t.Helper()
	dsn := testdb.DSN(t)
	return dsn
}

// migratedDB applies migrations and returns an open pool. Migrations are
// idempotent, so calling this from several tests is safe.
func migratedDB(t *testing.T) *DB {
	t.Helper()
	dsn := testDSN(t)
	ctx := context.Background()

	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}

	database, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(database.Close)
	return database
}
