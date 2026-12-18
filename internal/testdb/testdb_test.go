package testdb

import (
	"errors"
	"testing"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLookupUsesConfiguredDatabase(t *testing.T) {
	dsn, err := Lookup(env(map[string]string{"TEST_DATABASE_URL": "postgres://example/test"}))
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if dsn != "postgres://example/test" {
		t.Fatalf("dsn = %q", dsn)
	}
}

func TestLookupSkipsOutsideCI(t *testing.T) {
	_, err := Lookup(env(nil))
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}

// TestLookupFailsInCI is the guard: CI must never silently skip database
// tests because TEST_DATABASE_URL was not exported.
func TestLookupFailsInCI(t *testing.T) {
	for _, ci := range []string{"true", "1"} {
		_, err := Lookup(env(map[string]string{"CI": ci}))
		if err == nil {
			t.Fatalf("CI=%s: Lookup succeeded without TEST_DATABASE_URL", ci)
		}
		if errors.Is(err, ErrNotConfigured) {
			t.Fatalf("CI=%s: got ErrNotConfigured, want a hard failure", ci)
		}
	}
}
