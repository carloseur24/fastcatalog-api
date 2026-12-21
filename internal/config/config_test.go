package config

import (
	"strings"
	"testing"
)

func setMinimalEnv(t *testing.T) {
	t.Helper()
	t.Setenv("FC_DATABASE_URL", "postgres://user:pass@127.0.0.1:5432/fastcatalog")
	t.Setenv("FC_HTTP_ADDR", "127.0.0.1:8080")
	t.Setenv("FC_TENANT_SLUG", "fenixsoft")
	t.Setenv("FC_ENV", "development")
}

func TestLoadAppliesDefaults(t *testing.T) {
	setMinimalEnv(t)

	got, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.ImportMinRows != 50 {
		t.Errorf("ImportMinRows = %d, want 50", got.ImportMinRows)
	}
	if got.ImportMaxDropPct != 20 {
		t.Errorf("ImportMaxDropPct = %v, want 20", got.ImportMaxDropPct)
	}
	if got.SheetWriteEnable {
		t.Error("SheetWriteEnable = true, want false by default")
	}
	if got.ShortBaseURL != "" {
		t.Errorf("ShortBaseURL = %q, want empty by default", got.ShortBaseURL)
	}
	if len(got.TrustedProxies) != 2 {
		t.Fatalf("TrustedProxies = %v, want loopback defaults", got.TrustedProxies)
	}
}

func TestLoadRejectsInvalidTrustedProxy(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("FC_TRUSTED_PROXIES", "not-a-cidr")

	_, err := Load()
	if err == nil {
		t.Fatal("Load() error = nil, want an error")
	}
	if !strings.Contains(err.Error(), "FC_TRUSTED_PROXIES") {
		t.Fatalf("error = %q, want it to mention FC_TRUSTED_PROXIES", err)
	}
}

func TestLoadRejectsMissingDatabaseURL(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("FC_DATABASE_URL", "")

	_, err := Load()
	if err == nil {
		t.Fatal("Load() error = nil, want an error")
	}
	if !strings.Contains(err.Error(), "FC_DATABASE_URL") {
		t.Fatalf("error = %q, want it to mention FC_DATABASE_URL", err)
	}
}

func TestValidateRejectsImplausibleDropThreshold(t *testing.T) {
	c := Config{
		Env:              "development",
		HTTPAddr:         "127.0.0.1:8080",
		DatabaseURL:      "postgres://localhost/fastcatalog",
		TenantSlug:       "fenixsoft",
		ImportMinRows:    10,
		ImportMaxDropPct: 100,
	}
	if err := c.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want an error for a 100% drop threshold")
	}
}

func TestValidateRequiresKEKForSheetWritesInProduction(t *testing.T) {
	c := Config{
		Env:              "production",
		HTTPAddr:         "127.0.0.1:8080",
		DatabaseURL:      "postgres://localhost/fastcatalog",
		TenantSlug:       "fenixsoft",
		ImportMinRows:    10,
		ImportMaxDropPct: 20,
		SheetWriteEnable: true,
	}
	if err := c.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want an error without FC_KEK")
	}
}

func TestLoadCustomShortBaseURL(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("FC_SHORT_BASE_URL", "https://s.fenixsoft.com/")

	got, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.ShortBaseURL != "https://s.fenixsoft.com/" {
		t.Errorf("ShortBaseURL = %q, want https://s.fenixsoft.com/", got.ShortBaseURL)
	}
}
