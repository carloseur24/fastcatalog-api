// Package architecture enforces the import boundaries that keep the modular
// monolith from collapsing back into a transport-plus-SQL package.
package architecture

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func packageImports(t *testing.T) map[string][]string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "go", "list", "-f", `{{.ImportPath}}|{{join .Imports " "}}`, "./...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}

	packages := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		path, imports, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		packages[path] = strings.Fields(imports)
	}
	return packages
}

func hasPrefix(imports []string, prefix string) bool {
	for _, imported := range imports {
		if imported == prefix || strings.HasPrefix(imported, prefix+"/") {
			return true
		}
	}
	return false
}

func TestHTTPAPIDoesNotImportPgx(t *testing.T) {
	packages := packageImports(t)
	httpapi := "github.com/carloseur24/fastcatalog-api/internal/httpapi"
	imports, ok := packages[httpapi]
	if !ok {
		t.Fatalf("package %s not found", httpapi)
	}
	for _, forbidden := range []string{"github.com/jackc/pgx"} {
		if hasPrefix(imports, forbidden) {
			t.Errorf("%s imports %s; use a service or platform port instead", httpapi, forbidden)
		}
	}
}

func TestDomainPackagesDoNotImportPgx(t *testing.T) {
	packages := packageImports(t)
	for _, suffix := range []string{"internal/billing", "internal/stock", "internal/shortener"} {
		full := "github.com/carloseur24/fastcatalog-api/" + suffix
		imports, ok := packages[full]
		if !ok {
			t.Errorf("package %s not found", full)
			continue
		}
		if hasPrefix(imports, "github.com/jackc/pgx") {
			t.Errorf("%s imports pgx; SQL belongs in the postgres adapter", full)
		}
	}
}

func TestDomainPackagesDoNotImportNetHTTP(t *testing.T) {
	packages := packageImports(t)
	domain := []string{
		"internal/auth",
		"internal/billing",
		"internal/catalog",
		"internal/product",
		"internal/settings",
		"internal/audit",
		"internal/stock",
		"internal/sync",
		"internal/ops",
		"internal/shortener",
	}
	for _, suffix := range domain {
		full := "github.com/carloseur24/fastcatalog-api/" + suffix
		imports, ok := packages[full]
		if !ok {
			t.Errorf("package %s not found", full)
			continue
		}
		if hasPrefix(imports, "net/http") {
			t.Errorf("%s imports net/http; keep transport out of the domain", full)
		}
		if hasPrefix(imports, "github.com/carloseur24/fastcatalog-api/internal/httpapi") {
			t.Errorf("%s imports httpapi; cross-context access must use a port", full)
		}
	}
}
