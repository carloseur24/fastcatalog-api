package migrate

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Check is one expected-versus-actual comparison.
type Check struct {
	Name     string `json:"name"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	OK       bool   `json:"ok"`
}

// VerifyReport is the output of `verify`.
type VerifyReport struct {
	Checks []Check `json:"checks"`
	OK     bool    `json:"ok"`
}

// Verify compares the database against the snapshot that produced it.
func Verify(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, s *Snapshot) (*VerifyReport, error) {
	catalog, err := s.Load("catalog")
	if err != nil {
		return nil, err
	}
	invoices, err := s.Load("invoices")
	if err != nil {
		return nil, err
	}
	clients, err := s.Load("clients")
	if err != nil {
		return nil, err
	}
	movements, err := s.Load("stock_movements")
	if err != nil {
		return nil, err
	}
	priceChanges, err := s.Load("price_changes")
	if err != nil {
		return nil, err
	}
	aliases, err := s.Load("sku_aliases")
	if err != nil {
		return nil, err
	}
	config, err := s.Load("config")
	if err != nil {
		return nil, err
	}

	expectedProducts, expectedQuantity := 0, int64(0)
	expectedSkus := map[string]bool{}
	for _, product := range catalog {
		sku := product.Str("sku")
		if sku == "" || expectedSkus[sku] {
			continue
		}
		expectedSkus[sku] = true
		expectedProducts++
		expectedQuantity += int64(product.Int("quantity"))
	}

	expectedFolios := map[int]bool{}
	expectedInvoices, expectedLines := 0, 0
	expectedTotal := int64(0)
	for _, invoice := range invoices {
		folio, err := strconv.Atoi(invoice.Str("folio"))
		if err != nil || folio <= 0 || expectedFolios[folio] {
			continue
		}
		expectedFolios[folio] = true
		expectedInvoices++
		expectedTotal += MinorUnits(invoice.Float("total"))
		expectedLines += len(invoice.ObjectSlice("items"))
	}

	expectedMovements := len(movements)
	expectedPriceChanges := len(priceChanges)
	expectedAliases := len(aliases)

	// Every non-empty historical SKU gets a product link (catalog product,
	// alias, or retired placeholder). Only free-text lines with no SKU stay
	// unlinked.
	expectedOrphans := 0
	for _, invoice := range invoices {
		for _, item := range invoice.ObjectSlice("items") {
			if strings.TrimSpace(item.Str("sku")) == "" {
				expectedOrphans++
			}
		}
	}

	var (
		actualProducts, actualQuantity    int64
		actualInvoices, actualTotal       int64
		actualLines, actualMovements      int64
		actualPriceChanges, actualAliases int64
		actualClients, actualSettings     int64
		duplicateFolios, orphanLines      int64
		missingSlugs, duplicateSlugs      int64
	)

	if err := pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(quantity), 0)
		  FROM products
		 WHERE tenant_id = $1 AND legacy_id IS NOT NULL`, tenantID).Scan(&actualProducts, &actualQuantity); err != nil {
		return nil, fmt.Errorf("count products: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(total_minor), 0)
		  FROM invoices
		 WHERE tenant_id = $1 AND legacy_id IS NOT NULL`, tenantID).Scan(&actualInvoices, &actualTotal); err != nil {
		return nil, fmt.Errorf("count invoices: %w", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invoice_lines WHERE tenant_id = $1`, tenantID).Scan(&actualLines); err != nil {
		return nil, fmt.Errorf("count invoice lines: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM stock_movements
		 WHERE tenant_id = $1 AND reason <> 'opening_balance'`, tenantID).Scan(&actualMovements); err != nil {
		return nil, fmt.Errorf("count movements: %w", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM price_changes WHERE tenant_id = $1`, tenantID).Scan(&actualPriceChanges); err != nil {
		return nil, fmt.Errorf("count price changes: %w", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sku_aliases WHERE tenant_id = $1`, tenantID).Scan(&actualAliases); err != nil {
		return nil, fmt.Errorf("count sku aliases: %w", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM clients WHERE tenant_id = $1`, tenantID).Scan(&actualClients); err != nil {
		return nil, fmt.Errorf("count clients: %w", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tenant_settings WHERE tenant_id = $1`, tenantID).Scan(&actualSettings); err != nil {
		return nil, fmt.Errorf("count settings: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT folio FROM invoices WHERE tenant_id = $1 GROUP BY folio HAVING count(*) > 1
		) AS duplicates`, tenantID).Scan(&duplicateFolios); err != nil {
		return nil, fmt.Errorf("count duplicate folios: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM invoice_lines WHERE tenant_id = $1 AND product_id IS NULL`, tenantID).Scan(&orphanLines); err != nil {
		return nil, fmt.Errorf("count orphan lines: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM products
		 WHERE tenant_id = $1 AND legacy_id IS NOT NULL
		   AND (slug IS NULL OR slug = '')`, tenantID).Scan(&missingSlugs); err != nil {
		return nil, fmt.Errorf("count products without slug: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT slug FROM products
			 WHERE tenant_id = $1 AND slug IS NOT NULL
			 GROUP BY slug HAVING count(*) > 1
		) AS duplicates`, tenantID).Scan(&duplicateSlugs); err != nil {
		return nil, fmt.Errorf("count duplicate product slugs: %w", err)
	}

	report := &VerifyReport{OK: true}
	add := func(name string, expected, actual string) {
		check := Check{Name: name, Expected: expected, Actual: actual, OK: expected == actual}
		if !check.OK {
			report.OK = false
		}
		report.Checks = append(report.Checks, check)
	}

	add("products", strconv.Itoa(expectedProducts), strconv.FormatInt(actualProducts, 10))
	add("product quantity", strconv.FormatInt(expectedQuantity, 10), strconv.FormatInt(actualQuantity, 10))
	add("products without slug", "0", strconv.FormatInt(missingSlugs, 10))
	add("duplicate product slugs", "0", strconv.FormatInt(duplicateSlugs, 10))
	add("invoices", strconv.Itoa(expectedInvoices), strconv.FormatInt(actualInvoices, 10))
	add("invoice total (minor)", strconv.FormatInt(expectedTotal, 10), strconv.FormatInt(actualTotal, 10))
	add("invoice lines", strconv.Itoa(expectedLines), strconv.FormatInt(actualLines, 10))
	add("stock movements", strconv.Itoa(expectedMovements), strconv.FormatInt(actualMovements, 10))
	add("price changes", strconv.Itoa(expectedPriceChanges), strconv.FormatInt(actualPriceChanges, 10))
	add("sku aliases", strconv.Itoa(expectedAliases), strconv.FormatInt(actualAliases, 10))
	add("clients", strconv.Itoa(len(clients)), strconv.FormatInt(actualClients, 10))
	add("duplicate folios", "0", strconv.FormatInt(duplicateFolios, 10))
	add("invoice lines without product", strconv.Itoa(expectedOrphans), strconv.FormatInt(orphanLines, 10))

	expectedSections := 0
	for _, doc := range config {
		expectedSections++
		if doc.ID() == "tenant" && doc.Object("billing") != nil {
			expectedSections++
		}
	}
	if expectedSections < 2 {
		expectedSections = 2
	}
	add("settings sections", strconv.Itoa(expectedSections), strconv.FormatInt(actualSettings, 10))

	actualFolios, err := folioSet(ctx, pool, tenantID)
	if err != nil {
		return nil, err
	}
	add("folio set", folioList(expectedFolios), folioList(actualFolios))

	return report, nil
}

func folioSet(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) (map[int]bool, error) {
	rows, err := pool.Query(ctx, `SELECT folio FROM invoices WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list folios: %w", err)
	}
	defer rows.Close()

	out := map[int]bool{}
	for rows.Next() {
		var folio int
		if err := rows.Scan(&folio); err != nil {
			return nil, err
		}
		out[folio] = true
	}
	return out, rows.Err()
}

func folioList(set map[int]bool) string {
	folios := make([]int, 0, len(set))
	for folio := range set {
		folios = append(folios, folio)
	}
	sort.Ints(folios)
	return fmt.Sprint(folios)
}
