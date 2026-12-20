package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// tenantTables is the set of tables that must be filtered by tenant. It is
// intentionally explicit: adding a table forces a decision here rather than
// silently inheriting the wrong default.
var tenantTables = map[string]bool{
	"tenant_state":         true,
	"tenant_settings":      true,
	"users":                true,
	"sessions":             true,
	"devices":              true,
	"device_tokens":        true,
	"categories":           true,
	"products":             true,
	"product_slug_aliases": true,
	"product_skus":         true,
	"sku_aliases":          true,
	"product_images":       true,
	"clients":              true,
	"folio_ranges":         true,
	"invoices":             true,
	"invoice_lines":        true,
	"stock_movements":      true,
	"price_changes":        true,
	"jobs":                 true,
	"job_schedules":        true,
	"source_connections":   true,
	"sync_runs":            true,
	"source_snapshots":     true,
	"idempotency_keys":     true,
	"audit_log":            true,
}

var fromPattern = regexp.MustCompile(`(?i)\bFROM\s+([a-z_][a-z0-9_]*)`)

// TestQueriesAreTenantScoped scans SQL string literals in non-test Go files and
// fails when a tenant table is read without a tenant_id predicate in the same
// statement. It is a blunt instrument, but it catches the mistake that matters.
func TestQueriesAreTenantScoped(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()

	var checked int
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "vendor" || entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}

		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}

			value, unquoteErr := strconv.Unquote(literal.Value)
			if unquoteErr != nil {
				return true
			}

			for _, match := range fromPattern.FindAllStringSubmatch(value, -1) {
				table := strings.ToLower(match[1])
				if !tenantTables[table] {
					continue
				}
				checked++
				if !strings.Contains(strings.ToLower(value), "tenant_id") {
					t.Errorf("%s: query reads %q without a tenant_id predicate:\n%s",
						fset.Position(literal.Pos()), table, value)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}

	t.Logf("checked %d tenant-scoped FROM clauses", checked)
}
