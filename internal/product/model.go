// Package product owns the product model, validation and application services.
package product

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Status is the lifecycle state of a product.
type Status string

const (
	StatusActive            Status = "active"
	StatusMissingFromSource Status = "missing_from_source"
	StatusRetired           Status = "retired"
	StatusDraft             Status = "draft"
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusActive, StatusMissingFromSource, StatusRetired, StatusDraft:
		return true
	default:
		return false
	}
}

// Product is the admin read model. It mirrors the Firestore-owned fields the
// storefront edits, not just the columns the Sheet importer writes.
type Product struct {
	ID             uuid.UUID      `json:"id"`
	SKU            string         `json:"sku"`
	Name           string         `json:"name"`
	Slug           string         `json:"slug,omitempty"`
	CatalogName    string         `json:"catalog_name,omitempty"`
	Description    string         `json:"description,omitempty"`
	CategoryID     *uuid.UUID     `json:"category_id,omitempty"`
	Category       string         `json:"category,omitempty"`
	CategorySlug   string         `json:"category_slug,omitempty"`
	ItemType       string         `json:"item_type,omitempty"`
	Unit           string         `json:"unit,omitempty"`
	Status         string         `json:"status"`
	Quantity       int            `json:"quantity"`
	PriceVESMinor  int64          `json:"price_ves_minor"`
	PriceBCVMinor  int64          `json:"price_bcv_minor"`
	PriceUSDMinor  int64          `json:"price_usd_minor"`
	SearchKeywords []string       `json:"search_keywords,omitempty"`
	Condition      map[string]any `json:"condition,omitempty"`
	Facts          map[string]any `json:"facts,omitempty"`
	Listing        map[string]any `json:"listing,omitempty"`
	Availability   string         `json:"availability,omitempty"`
	WarrantyDays   *int           `json:"warranty_days,omitempty"`
	EntryDate      string         `json:"entry_date,omitempty"`
	// ImageAdjustments mirrors the storefront's per-image crop/filter map.
	ImageAdjustments map[string]any `json:"image_adjustments,omitempty"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// Prices are the three minor-unit price columns.
type Prices struct {
	VES int64
	BCV int64
	USD int64
}

// ListFilter selects a page of products.
type ListFilter struct {
	Status string
	Cursor string
	Limit  int
}

// ListResult is one keyset page.
type ListResult struct {
	Items      []Product
	NextCursor string
}

// CreateInput is the validated product creation command.
type CreateInput struct {
	SKU           string     `json:"sku"`
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Slug          string     `json:"slug"`
	CategoryID    *uuid.UUID `json:"category_id"`
	ItemType      string     `json:"item_type"`
	Unit          string     `json:"unit"`
	Quantity      int        `json:"quantity"`
	PriceVESMinor int64      `json:"price_ves_minor"`
	PriceBCVMinor int64      `json:"price_bcv_minor"`
	PriceUSDMinor int64      `json:"price_usd_minor"`
}

// UpdateInput is a partial product update. Nil means "leave unchanged".
type UpdateInput struct {
	SKU         *string    `json:"sku"`
	Name        *string    `json:"name"`
	Description *string    `json:"description"`
	Subcategory *string    `json:"subcategory"`
	Slug        *string    `json:"slug"`
	CategoryID  *uuid.UUID `json:"category_id"`
	ItemType    *string    `json:"item_type"`
	Unit        *string    `json:"unit"`
	Status      *Status    `json:"status"`
	// Firestore-owned fields. A non-nil map replaces the column; an explicit
	// `{}` clears it, and `null`/absent leaves it untouched.
	CatalogName    *string        `json:"catalog_name"`
	SearchKeywords *[]string      `json:"search_keywords"`
	Condition      map[string]any `json:"condition"`
	Facts          map[string]any `json:"facts"`
	Listing        map[string]any `json:"listing"`
	Availability   *string        `json:"availability"`
	WarrantyDays   *int           `json:"warranty_days"`
	EntryDate      *string        `json:"entry_date"`
	// ImageAdjustments replaces the per-image crop/filter map when non-nil.
	ImageAdjustments map[string]any `json:"image_adjustments"`
}

// PriceInput updates a product's prices and records the change.
type PriceInput struct {
	VES    int64  `json:"price_ves_minor"`
	BCV    int64  `json:"price_bcv_minor"`
	USD    int64  `json:"price_usd_minor"`
	Source string `json:"source"`
}

// PriceChange reports the USD movement for the audit trail.
type PriceChange struct {
	BeforeUSDMinor int64 `json:"before_usd_minor"`
	AfterUSDMinor  int64 `json:"after_usd_minor"`
}

// ImportRow is one row produced by the sheet parser.
type ImportRow struct {
	SKU           string
	Name          string
	Category      string
	ItemType      string
	Unit          string
	Quantity      int
	PriceVESMinor int64
	PriceBCVMinor int64
	PriceUSDMinor int64
}

// Domain errors mapped to HTTP problems by the transport.
var (
	ErrNotFound      = errors.New("product not found")
	ErrInvalidInput  = errors.New("invalid product input")
	ErrAlreadyExists = errors.New("product already exists")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidInput, fmt.Sprintf(format, args...))
}

func normalizeCreate(input CreateInput) (CreateInput, error) {
	input.SKU = strings.TrimSpace(input.SKU)
	input.Name = strings.TrimSpace(input.Name)
	if input.SKU == "" || input.Name == "" {
		return input, invalid("sku and name are required")
	}
	input.Slug = strings.TrimSpace(input.Slug)
	if input.Slug != "" {
		input.Slug = NormalizeSlug(input.Slug)
		if input.Slug == "" {
			return input, invalid("slug is not valid")
		}
	}
	if input.Unit == "" {
		input.Unit = "unidad"
	}
	if input.PriceVESMinor < 0 || input.PriceBCVMinor < 0 || input.PriceUSDMinor < 0 {
		return input, invalid("prices must not be negative")
	}
	return input, nil
}
