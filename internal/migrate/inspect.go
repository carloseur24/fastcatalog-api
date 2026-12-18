package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// FieldStat summarises one field across a collection.
type FieldStat struct {
	Present int            `json:"present"`
	Nulls   int            `json:"nulls"`
	Types   map[string]int `json:"types"`
}

// CollectionReport summarises one collection.
type CollectionReport struct {
	Count    int                  `json:"count"`
	Complete bool                 `json:"complete"`
	HashOK   bool                 `json:"hash_ok"`
	Fields   map[string]FieldStat `json:"fields"`
}

// InspectReport is the output of `inspect`.
type InspectReport struct {
	Project     string                      `json:"project"`
	Total       int                         `json:"total"`
	Collections map[string]CollectionReport `json:"collections"`
	Issues      []string                    `json:"issues"`
}

// Inspect describes the snapshot and flags data that will not map cleanly.
func Inspect(s *Snapshot) (*InspectReport, error) {
	report := &InspectReport{
		Project:     s.Manifest.Project,
		Collections: map[string]CollectionReport{},
	}

	for _, name := range s.Names() {
		meta := s.Manifest.Collections[name]
		fields := map[string]FieldStat{}

		err := s.Iterate(name, func(r Record) error {
			for key, value := range r {
				if strings.HasPrefix(key, "$") {
					continue
				}
				stat := fields[key]
				if stat.Types == nil {
					stat.Types = map[string]int{}
				}
				stat.Present++
				if value == nil {
					stat.Nulls++
				} else {
					stat.Types[typeName(value)]++
				}
				fields[key] = stat
			}
			return nil
		})
		if err != nil {
			return nil, err
		}

		hashOK, err := fileHashMatches(filepath.Join(s.Dir, name+".ndjson"), meta.SHA256)
		if err != nil {
			return nil, err
		}

		report.Collections[name] = CollectionReport{
			Count:    meta.Count,
			Complete: meta.Complete,
			HashOK:   hashOK,
			Fields:   fields,
		}
		report.Total += meta.Count
	}

	issues, err := inspectIssues(s)
	if err != nil {
		return nil, err
	}
	report.Issues = issues
	return report, nil
}

func typeName(value any) string {
	switch value.(type) {
	case string:
		return "string"
	case float64, int, int64:
		return "number"
	case bool:
		return "bool"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "unknown"
	}
}

func fileHashMatches(path, want string) (bool, error) {
	if want == "" {
		return false, nil
	}
	file, err := os.Open(path) //nolint:gosec // path is the operator-supplied snapshot directory.
	if err != nil {
		return false, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return false, fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(hash.Sum(nil)) == want, nil
}

func inspectIssues(s *Snapshot) ([]string, error) {
	var issues []string

	catalog, err := s.Load("catalog")
	if err != nil {
		return nil, err
	}
	categories, err := s.Load("categories")
	if err != nil {
		return nil, err
	}
	invoices, err := s.Load("invoices")
	if err != nil {
		return nil, err
	}
	skuIndex, err := s.Load("sku_index")
	if err != nil {
		return nil, err
	}
	aliases, err := s.Load("sku_aliases")
	if err != nil {
		return nil, err
	}
	invoiceFolios, err := s.Load("invoice_folios")
	if err != nil {
		return nil, err
	}

	productIDs := map[string]bool{}
	productSkus := map[string]bool{}
	categoryNames := map[string]bool{}
	for _, c := range categories {
		categoryNames[c.Str("name")] = true
	}

	duplicateSkus := 0
	missingCategory := map[string]int{}
	noImages := 0
	for _, p := range catalog {
		if id := p.Str("productId"); id != "" {
			productIDs[id] = true
		} else {
			issues = append(issues, fmt.Sprintf("catalog %s: missing productId", p.ID()))
		}
		sku := p.Str("sku")
		switch {
		case sku == "":
			issues = append(issues, fmt.Sprintf("catalog %s: missing sku", p.ID()))
		case productSkus[sku]:
			duplicateSkus++
		default:
			productSkus[sku] = true
		}
		if cat := p.Str("category"); cat != "" && !categoryNames[cat] {
			missingCategory[cat]++
		}
		if p.Str("drive_file_id") == "" && len(p.Strings("drive_file_ids")) == 0 {
			noImages++
		}
	}
	if duplicateSkus > 0 {
		issues = append(issues, fmt.Sprintf("catalog: %d duplicate sku values", duplicateSkus))
	}
	for name, count := range missingCategory {
		issues = append(issues, fmt.Sprintf("catalog: %d products reference unknown category %q", count, name))
	}
	if noImages > 0 {
		issues = append(issues, fmt.Sprintf("catalog: %d products have no image", noImages))
	}

	staleIndex := 0
	resolvedBySku := 0
	for _, entry := range skuIndex {
		if !productIDs[entry.Str("productId")] {
			staleIndex++
		}
		if productSkus[entry.Str("sku")] {
			resolvedBySku++
		}
	}
	if staleIndex > 0 {
		issues = append(issues, fmt.Sprintf("sku_index: %d/%d entries point at product ids that no longer exist (resolve by sku instead)",
			staleIndex, len(skuIndex)))
	}
	issues = append(issues, fmt.Sprintf("sku_index: %d/%d entries resolve by sku", resolvedBySku, len(skuIndex)))

	for _, alias := range aliases {
		productID := alias.Str("productId")
		sku := alias.Str("sku")
		if !productIDs[productID] && !productSkus[sku] {
			issues = append(issues, fmt.Sprintf("sku_aliases %s: unresolved product %q / sku %q",
				alias.ID(), productID, sku))
		}
	}

	invoiceByID := map[string]bool{}
	for _, inv := range invoices {
		invoiceByID[inv.ID()] = true
		if id := inv.Str("id"); id != "" {
			invoiceByID[id] = true
		}
	}
	for _, reservation := range invoiceFolios {
		if invoiceID := reservation.Str("invoiceId"); invoiceID != "" && !invoiceByID[invoiceID] {
			issues = append(issues, fmt.Sprintf("invoice_folios %s: points at missing invoice %q",
				reservation.ID(), invoiceID))
		}
	}

	folios := map[int]bool{}
	for _, inv := range invoices {
		raw := inv.Str("folio")
		folio, err := strconv.Atoi(raw)
		if err != nil || folio <= 0 {
			issues = append(issues, fmt.Sprintf("invoices %s: unparseable folio %q", inv.ID(), raw))
			continue
		}
		if folios[folio] {
			issues = append(issues, fmt.Sprintf("invoices: duplicate folio %d", folio))
		}
		folios[folio] = true

		var lineTotal float64
		for _, item := range inv.ObjectSlice("items") {
			lineTotal += item.Float("price") * item.Float("qty")
			if item.Str("sku") == "" {
				issues = append(issues, fmt.Sprintf("invoices %s: line without sku", inv.ID()))
			}
		}
		if diff := lineTotal - inv.Float("subtotal"); diff > 0.01 || diff < -0.01 {
			issues = append(issues, fmt.Sprintf("invoices %s: line total %.2f differs from subtotal %.2f", inv.ID(), lineTotal, inv.Float("subtotal")))
		}
	}

	numbers := make([]int, 0, len(folios))
	for folio := range folios {
		numbers = append(numbers, folio)
	}
	sort.Ints(numbers)
	var gaps []string
	for i := 1; i < len(numbers); i++ {
		if numbers[i] != numbers[i-1]+1 {
			gaps = append(gaps, fmt.Sprintf("%d→%d", numbers[i-1], numbers[i]))
		}
	}
	if len(gaps) > 0 {
		issues = append(issues, fmt.Sprintf("invoices: folio gaps %s (voided or deleted bills)", strings.Join(gaps, ", ")))
	}

	return issues, nil
}
