// Package catalog owns the storefront read model: one immutable snapshot per
// tenant, rebuilt when catalog_version changes.
package catalog

import (
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Product is the storefront projection. It deliberately omits supplier, cost,
// legacy and audit fields.
type Product struct {
	ID             uuid.UUID      `json:"id"`
	SKU            string         `json:"sku"`
	Name           string         `json:"name"`
	Slug           string         `json:"slug,omitempty"`
	CatalogName    string         `json:"catalog_name,omitempty"`
	Description    string         `json:"description,omitempty"`
	Category       string         `json:"category,omitempty"`
	CategorySlug   string         `json:"category_slug,omitempty"`
	Subcategory    string         `json:"subcategory,omitempty"`
	ItemType       string         `json:"item_type,omitempty"`
	Unit           string         `json:"unit"`
	Quantity       int            `json:"quantity"`
	PriceVESMinor  int64          `json:"price_ves_minor"`
	PriceBCVMinor  int64          `json:"price_bcv_minor"`
	PriceUSDMinor  int64          `json:"price_usd_minor"`
	SearchKeywords []string       `json:"search_keywords,omitempty"`
	Condition      map[string]any `json:"condition,omitempty"`
	Facts          map[string]any `json:"facts,omitempty"`
	Listing        map[string]any `json:"listing,omitempty"`
	// ImageAdjustments mirrors the storefront's per-image crop/filter map,
	// keyed by Drive file id. Optional: an empty map is omitted.
	ImageAdjustments map[string]any `json:"image_adjustments,omitempty"`
	// Media is the ordered gallery with its type/poster/alt metadata, matching
	// the Firestore `media[]` entries the product page renders.
	Media        []Media   `json:"media,omitempty"`
	Availability string    `json:"availability,omitempty"`
	WarrantyDays *int      `json:"warranty_days,omitempty"`
	EntryDate    string    `json:"entry_date,omitempty"`
	Rating       *float64  `json:"rating,omitempty"`
	ReviewCount  int       `json:"review_count,omitempty"`
	Images       []string  `json:"images"`
	CreatedAt    time.Time `json:"created_at"`
}

// Media is one gallery entry (photo or proof video). The JSON keys use the
// storefront's camelCase shape so the API payload can be crossed over without a
// second contract.
type Media struct {
	Type        string `json:"type"`
	DriveFileID string `json:"driveFileId,omitempty"`
	URL         string `json:"url,omitempty"`
	PosterURL   string `json:"posterUrl,omitempty"`
	Alt         string `json:"alt,omitempty"`
}

// InStock reports whether the product should be offered.
func (p Product) InStock() bool { return p.Quantity > 0 }

// Category is one node of the category tree.
type Category struct {
	ID        uuid.UUID `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	Parent    string    `json:"parent_slug,omitempty"`
	SortOrder int       `json:"sort_order"`
}

// Snapshot is the complete public read model for one tenant.
type Snapshot struct {
	Version    int64          `json:"version"`
	Tenant     map[string]any `json:"tenant"`
	Categories []Category     `json:"categories"`
	Products   []Product      `json:"products"`

	aliases map[string]uuid.UUID
	bySKU   map[string]int
	bySlug  map[string]int
	byAlias map[string]int
}

// Build indexes the snapshot. Called once after loading.
func (s *Snapshot) Build() {
	s.bySKU = make(map[string]int, len(s.Products))
	s.bySlug = make(map[string]int, len(s.Products))
	s.byAlias = make(map[string]int, len(s.aliases))
	byID := make(map[uuid.UUID]int, len(s.Products))

	for i, product := range s.Products {
		s.bySKU[product.SKU] = i
		byID[product.ID] = i
		if product.Slug != "" {
			s.bySlug[product.Slug] = i
		}
	}
	for alias, productID := range s.aliases {
		if index, ok := byID[productID]; ok {
			s.byAlias[alias] = index
		}
	}
}

// ProductBySKU returns a product by its SKU.
func (s *Snapshot) ProductBySKU(sku string) (Product, bool) {
	return s.byIndex(s.bySKU, sku)
}

// ProductBySlug returns a product by its canonical slug.
func (s *Snapshot) ProductBySlug(slug string) (Product, bool) {
	return s.byIndex(s.bySlug, slug)
}

// ProductByAlias returns a product by a historical slug. Canonical slugs are
// deliberately separate: the storefront resolves exact slug/SKU before aliases.
func (s *Snapshot) ProductByAlias(alias string) (Product, bool) {
	return s.byIndex(s.byAlias, alias)
}

func (s *Snapshot) byIndex(index map[string]int, key string) (Product, bool) {
	position, ok := index[key]
	if !ok {
		return Product{}, false
	}
	return s.Products[position], true
}

// Filter applies the storefront's category and text filters.
func (s *Snapshot) Filter(category, query string) []Product {
	if category == "" && query == "" {
		return s.Products
	}

	needle := strings.ToLower(strings.TrimSpace(query))
	out := make([]Product, 0, len(s.Products))
	for _, product := range s.Products {
		if category != "" && product.CategorySlug != category {
			continue
		}
		if needle != "" && !matches(product, needle) {
			continue
		}
		out = append(out, product)
	}
	return out
}

func matches(product Product, needle string) bool {
	haystack := []string{product.SKU, product.Name, product.CatalogName, product.Description, product.Category, product.Subcategory}
	haystack = append(haystack, product.SearchKeywords...)
	for _, value := range haystack {
		if strings.Contains(strings.ToLower(value), needle) {
			return true
		}
	}
	return false
}

// Page returns a cursor slice. The cursor is the last SKU of the previous page.
func Page(products []Product, cursor string, limit int) (items []Product, next string) {
	if limit <= 0 || limit > 100 {
		limit = 24
	}

	start := 0
	if cursor != "" {
		start = sort.Search(len(products), func(i int) bool {
			return products[i].SKU > cursor
		})
	}

	end := start + limit
	if end > len(products) {
		end = len(products)
	}
	if start >= len(products) {
		return []Product{}, ""
	}

	items = products[start:end]
	if end < len(products) {
		next = items[len(items)-1].SKU
	}
	return items, next
}
