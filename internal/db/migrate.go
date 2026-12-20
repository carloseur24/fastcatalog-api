package db

import (
	"context"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/migrations"
)

// migrationLockID serialises concurrent deploys. The value is arbitrary but
// must never change, or two deploys could apply migrations at the same time.
const migrationLockID int64 = 0x66636170 // "fcap"

type migration struct {
	version int64
	name    string
	up      string
	down    string
}

// MigrateUp applies every pending migration inside one transaction.
func MigrateUp(ctx context.Context, dsn string) error {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open migration pool: %w", err)
	}
	defer pool.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockID); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    bigint PRIMARY KEY,
			name       text NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, tx)
	if err != nil {
		return err
	}

	all, err := loadMigrations()
	if err != nil {
		return err
	}

	for _, m := range all {
		if applied[m.version] {
			continue
		}
		if _, err := tx.Exec(ctx, m.up); err != nil {
			return fmt.Errorf("apply %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`,
			m.version, m.name); err != nil {
			return fmt.Errorf("record %s: %w", m.name, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	return nil
}

// MigrateDown rolls back the most recently applied migration.
func MigrateDown(ctx context.Context, dsn string) error {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open migration pool: %w", err)
	}
	defer pool.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockID); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}

	var version int64
	err = tx.QueryRow(ctx, `SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&version)
	if err != nil {
		return fmt.Errorf("find last migration: %w", err)
	}

	all, err := loadMigrations()
	if err != nil {
		return err
	}
	var target *migration
	for i := range all {
		if all[i].version == version {
			target = &all[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("migration %d is recorded but its file is missing", version)
	}
	if strings.TrimSpace(target.down) == "" {
		return fmt.Errorf("migration %s has no down section", target.name)
	}

	if _, err := tx.Exec(ctx, target.down); err != nil {
		return fmt.Errorf("roll back %s: %w", target.name, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, version); err != nil {
		return fmt.Errorf("unrecord %s: %w", target.name, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit rollback: %w", err)
	}
	return nil
}

// MigrateStatus prints applied and pending migrations.
func MigrateStatus(ctx context.Context, dsn string) error {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open migration pool: %w", err)
	}
	defer pool.Close()

	all, err := loadMigrations()
	if err != nil {
		return err
	}

	applied := map[int64]bool{}
	rows, err := pool.Query(ctx, `SELECT version FROM schema_migrations`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var version int64
			if err := rows.Scan(&version); err != nil {
				return err
			}
			applied[version] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}

	for _, m := range all {
		state := "pending"
		if applied[m.version] {
			state = "applied"
		}
		fmt.Printf("%04d %-40s %s\n", m.version, m.name, state)
	}
	return nil
}

func appliedVersions(ctx context.Context, tx pgx.Tx) (map[int64]bool, error) {
	rows, err := tx.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	defer rows.Close()

	applied := map[int64]bool{}
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return applied, nil
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}

	var out []migration
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}

		raw, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}

		version, err := parseVersion(name)
		if err != nil {
			return nil, err
		}
		up, down, err := splitSections(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}

		out = append(out, migration{version: version, name: name, up: up, down: down})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })

	seen := map[int64]bool{}
	for _, m := range out {
		if seen[m.version] {
			return nil, fmt.Errorf("duplicate migration version %d", m.version)
		}
		seen[m.version] = true
	}
	return out, nil
}

func parseVersion(name string) (int64, error) {
	prefix, _, ok := strings.Cut(name, "_")
	if !ok {
		return 0, fmt.Errorf("migration %q must start with a numeric prefix", name)
	}
	version, err := strconv.ParseInt(prefix, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("migration %q has a non-numeric prefix: %w", name, err)
	}
	return version, nil
}

// splitSections extracts the Up and Down bodies from a goose-style file. The
// marker lines themselves are dropped so the bodies can be executed as-is.
func splitSections(content string) (up, down string, err error) {
	const (
		markerUp   = "-- +goose Up"
		markerDown = "-- +goose Down"
	)

	var upLines, downLines []string
	section := ""

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case markerUp:
			section = "up"
			continue
		case markerDown:
			section = "down"
			continue
		}
		if strings.HasPrefix(trimmed, "-- +goose Statement") {
			continue
		}

		switch section {
		case "up":
			upLines = append(upLines, line)
		case "down":
			downLines = append(downLines, line)
		}
	}

	if strings.TrimSpace(strings.Join(upLines, "\n")) == "" {
		return "", "", fmt.Errorf("missing %s section", markerUp)
	}
	return strings.Join(upLines, "\n"), strings.Join(downLines, "\n"), nil
}
