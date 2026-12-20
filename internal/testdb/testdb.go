// Package testdb centralizes how tests decide whether a PostgreSQL database is
// available. Local runs may skip database tests when TEST_DATABASE_URL is unset;
// CI must fail instead, because a silently skipped suite is not a green suite.
package testdb

import (
	"errors"
	"os"
	"testing"
)

// ErrNotConfigured reports that no test database was configured outside CI.
var ErrNotConfigured = errors.New("TEST_DATABASE_URL is not set")

// Lookup resolves the test database URL from the provided environment getter.
// It returns ErrNotConfigured when the variable is absent and CI is not
// enabled, and a hard error when CI is enabled without a database.
func Lookup(getenv func(string) string) (string, error) {
	if dsn := getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn, nil
	}
	if isCI(getenv("CI")) {
		return "", errors.New("TEST_DATABASE_URL must be set when CI is enabled")
	}
	return "", ErrNotConfigured
}

// DSN returns the configured test database URL. It skips locally and fails in
// CI when the variable is missing.
func DSN(t testing.TB) string {
	t.Helper()

	dsn, err := Lookup(os.Getenv)
	switch {
	case errors.Is(err, ErrNotConfigured):
		t.Skip("TEST_DATABASE_URL is not set; skipping database test (set CI=false to skip in CI)")
	case err != nil:
		t.Fatal(err)
	}
	return dsn
}

func isCI(value string) bool {
	return value == "true" || value == "1"
}
