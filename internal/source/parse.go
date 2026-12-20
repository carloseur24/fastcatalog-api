// Package source reads the catalog from an external source and imports it into
// PostgreSQL. The Sheet is volatile input: absence retires, it never deletes.
package source

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/carloseur24/fastcatalog-api/internal/platform/textutil"
)

// Row is one parsed catalog row.
type Row struct {
	SKU      string
	Name     string
	Category string
	ItemType string
	Unit     string
	Quantity int
	PriceVES float64
	PriceBCV float64
	PriceUSD float64
}

// sectionPrefixes mirrors src/lib/sku-generator.ts. Keeping the same prefixes is
// what stops a re-import from minting new SKUs.
var sectionPrefixes = map[string]string{
	"PSP/PSVITA":              "PSP",
	"PS2":                     "PS2",
	"PS3":                     "PS3",
	"PS4":                     "PS4",
	"PS5":                     "PS5",
	"PC / LAPTOPS":            "PC-LAPTOP",
	"Nintendo Switch":         "NSW",
	"Nintendo DS/3DS/GAMEBOY": "NDS",
	"Nintendo WII / Gamecube": "NWII",
	"XBOX 360":                "XBOX360",
	"Televisores":             "TV",
	"CONTROLES":               "CTRL",
	"ACCESORIOS":              "ACC",
	"FRASCOS":                 "FRASCOS",
	"Celulares":               "CEL",
}

// SKUGenerator produces deterministic, collision-free SKUs for one parse.
type SKUGenerator struct {
	used map[string]bool
}

// NewSKUGenerator returns a fresh generator.
func NewSKUGenerator() *SKUGenerator { return &SKUGenerator{used: map[string]bool{}} }

// Generate mirrors the TypeScript implementation exactly.
func (g *SKUGenerator) Generate(name, section string) string {
	base := skuPrefixFor(section) + "-" + textutil.Slugify(name)
	sku := base
	for counter := 2; g.used[sku]; counter++ {
		sku = base + "-" + strconv.Itoa(counter)
	}
	g.used[sku] = true
	return sku
}

func skuPrefixFor(section string) string {
	if prefix, ok := sectionPrefixes[section]; ok {
		return prefix
	}
	slug := strings.ReplaceAll(textutil.Slugify(section), "-", "")
	return slug[:min(6, len(slug))]
}

// ParseRows turns the sheet grid into catalog rows. The sheet lays several
// category blocks side by side; each block starts at a "Tipo" header cell and
// every following data row repeats the same six-column shape.
func ParseRows(grid [][]string) []Row {
	type block struct {
		offset   int
		category string
	}
	var (
		blocks    []block
		rows      []Row
		generator = NewSKUGenerator()
	)

	for _, cells := range grid {
		if len(cells) == 0 {
			continue
		}

		isHeader := false
		for index, cell := range cells {
			if !strings.EqualFold(strings.TrimSpace(cell), "Tipo") {
				continue
			}
			isHeader = true
			category := ""
			if index+1 < len(cells) {
				category = strings.TrimSpace(cells[index+1])
			}
			updated := false
			for i := range blocks {
				if blocks[i].offset == index {
					blocks[i].category = category
					updated = true
					break
				}
			}
			if !updated {
				blocks = append(blocks, block{offset: index, category: category})
			}
		}
		if isHeader || len(blocks) == 0 {
			continue
		}

		for _, b := range blocks {
			if b.offset+1 >= len(cells) {
				continue
			}
			kind := strings.TrimSpace(cells[b.offset])
			name := strings.TrimSpace(cells[b.offset+1])
			if name == "" {
				continue
			}
			rows = append(rows, Row{
				SKU:      generator.Generate(name, b.category),
				Name:     name,
				Category: b.category,
				ItemType: NormalizeKind(kind),
				Unit:     "unidad",
				Quantity: atoi(cellAt(cells, b.offset+2)),
				PriceVES: ParsePrice(cellAt(cells, b.offset+3)),
				PriceBCV: ParsePrice(cellAt(cells, b.offset+4)),
				PriceUSD: ParsePrice(cellAt(cells, b.offset+5)),
			})
		}
	}
	return rows
}

func cellAt(cells []string, index int) string {
	if index < 0 || index >= len(cells) {
		return ""
	}
	return cells[index]
}

func atoi(raw string) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	return value
}

func foldAccents(value string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(value) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ParsePrice converts the sheet's "Bs 1.234,56" style and plain decimal values
// such as "1234.56" or "12.50" to a float.
func ParsePrice(raw string) float64 {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0
	}
	switch {
	case strings.HasPrefix(value, "Bs."):
		value = value[len("Bs."):]
	case strings.HasPrefix(value, "Bs"):
		value = value[len("Bs"):]
	case strings.HasPrefix(value, "$"):
		value = value[1:]
	}
	value = strings.TrimSpace(value)

	switch {
	case strings.Contains(value, ","):
		// Venezuelan notation: dots group thousands, comma is the decimal mark.
		value = strings.ReplaceAll(value, ".", "")
		value = strings.ReplaceAll(value, ",", ".")
	case strings.Count(value, ".") > 1:
		value = strings.ReplaceAll(value, ".", "")
	default:
		// A single dot with a 1-3 digit group before and exactly 3 digits after
		// is a thousands separator ("1.000"); everything else is a decimal dot.
		if parts := strings.Split(value, "."); len(parts) == 2 &&
			len(parts[0]) > 0 && len(parts[0]) <= 3 && len(parts[1]) == 3 {
			value = parts[0] + parts[1]
		}
	}

	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0
	}
	return parsed
}

// NormalizeKind folds the sheet's free-text label onto the canonical vocabulary.
func NormalizeKind(raw string) string {
	key := strings.ToLower(strings.TrimSpace(foldAccents(raw)))
	switch key {
	case "juego", "juegos":
		return "juego"
	case "consola", "consolas":
		return "consola"
	case "control", "controles", "mando", "mandos":
		return "control"
	case "equipo", "equipos":
		return "equipo"
	case "monitor", "monitores", "televisor", "televisores":
		return "monitor"
	case "pieza", "piezas", "repuesto", "repuestos":
		return "pieza"
	case "accesorio", "accesorios", "periferico", "perifericos":
		return "accesorio"
	case "celular", "celulares", "telefono", "telefonos":
		return "celular"
	case "frasco", "frascos":
		return "frasco"
	default:
		return ""
	}
}
