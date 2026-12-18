// Package config loads and validates the service configuration.
//
// Every value comes from the environment so the same binary runs on a laptop,
// in CI and on the VPS. Nothing here reads a file or a secret store.
package config

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// Config is the resolved configuration for fastcatalogd and the migrate CLI.
type Config struct {
	Env              string
	HTTPAddr         string
	DatabaseURL      string
	TenantSlug       string
	ImportMinRows    int
	ImportMaxDropPct float64
	SheetWriteEnable bool
	KEK              string
	SheetID          string
	SheetRange       string
	GoogleCredsFile  string
	RepoRoot         string
	CloudflareZoneID string
	CloudflareToken  string
	ShortBaseURL     string
	TrustedProxies   []netip.Prefix
}

// Load reads the environment, applies defaults and validates the result.
func Load() (Config, error) {
	c := Config{
		Env:              getenv("FC_ENV", "development"),
		HTTPAddr:         getenv("FC_HTTP_ADDR", "127.0.0.1:8080"),
		DatabaseURL:      os.Getenv("FC_DATABASE_URL"),
		TenantSlug:       getenv("FC_TENANT_SLUG", "fenixsoft"),
		ImportMinRows:    50,
		ImportMaxDropPct: 20,
		SheetWriteEnable: false,
		KEK:              os.Getenv("FC_KEK"),
		SheetID:          os.Getenv("FC_SHEET_ID"),
		SheetRange:       getenv("FC_SHEET_RANGE", "Inventario!A1:N2000"),
		GoogleCredsFile:  os.Getenv("FC_GOOGLE_CREDENTIALS_FILE"),
		RepoRoot:         getenv("FC_REPO_ROOT", "."),
		CloudflareZoneID: os.Getenv("FC_CLOUDFLARE_ZONE_ID"),
		CloudflareToken:  os.Getenv("FC_CLOUDFLARE_API_TOKEN"),
		ShortBaseURL:     os.Getenv("FC_SHORT_BASE_URL"),
	}
	trusted, err := parsePrefixes(getenv("FC_TRUSTED_PROXIES", "127.0.0.1/32,::1/128"))
	if err != nil {
		return Config{}, err
	}
	c.TrustedProxies = trusted

	if raw := os.Getenv("FC_IMPORT_MIN_ROWS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return Config{}, fmt.Errorf("FC_IMPORT_MIN_ROWS: %w", err)
		}
		c.ImportMinRows = n
	}

	if raw := os.Getenv("FC_IMPORT_MAX_DROP_PCT"); raw != "" {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return Config{}, fmt.Errorf("FC_IMPORT_MAX_DROP_PCT: %w", err)
		}
		c.ImportMaxDropPct = f
	}

	if raw := os.Getenv("FC_SHEET_WRITE_ENABLED"); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("FC_SHEET_WRITE_ENABLED: %w", err)
		}
		c.SheetWriteEnable = b
	}

	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Validate reports every configuration problem it can find at once.
func (c Config) Validate() error {
	var problems []string

	if strings.TrimSpace(c.DatabaseURL) == "" {
		problems = append(problems, "FC_DATABASE_URL is required")
	}
	if strings.TrimSpace(c.HTTPAddr) == "" {
		problems = append(problems, "FC_HTTP_ADDR is required")
	}
	if strings.TrimSpace(c.TenantSlug) == "" {
		problems = append(problems, "FC_TENANT_SLUG is required")
	}
	if c.ImportMinRows <= 0 {
		problems = append(problems, "FC_IMPORT_MIN_ROWS must be greater than zero")
	}
	if c.ImportMaxDropPct <= 0 || c.ImportMaxDropPct >= 100 {
		problems = append(problems, "FC_IMPORT_MAX_DROP_PCT must be between 0 and 100")
	}
	if c.Env == "production" && c.SheetWriteEnable && c.KEK == "" {
		problems = append(problems, "FC_KEK is required when FC_SHEET_WRITE_ENABLED is true in production")
	}

	if len(problems) > 0 {
		return fmt.Errorf("invalid configuration: %s", strings.Join(problems, "; "))
	}
	return nil
}

// IsProduction reports whether the service runs with production defaults.
func (c Config) IsProduction() bool { return c.Env == "production" }

func parsePrefixes(raw string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("FC_TRUSTED_PROXIES: %q: %w", value, err)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func getenv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
