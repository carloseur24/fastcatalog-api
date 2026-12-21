package product

import (
	"context"
	"strings"

	"github.com/google/uuid"

	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
)

// Repository is the persistence port for the admin product application.
type Repository interface {
	List(ctx context.Context, tenantID uuid.UUID, filter ListFilter) (ListResult, error)
	Get(ctx context.Context, tenantID, id uuid.UUID) (*Product, error)
	Create(ctx context.Context, tenantID uuid.UUID, input CreateInput, productID uuid.UUID, actor *uuid.UUID) (*Product, error)
	Update(ctx context.Context, tenantID, id uuid.UUID, input UpdateInput, actor *uuid.UUID) (*Product, error)
	UpdatePrice(ctx context.Context, tenantID, id uuid.UUID, prices Prices, source string, actorUserID *uuid.UUID) (PriceChange, error)
}

// ImportWriter is the persistence port used by the sheet importer. It accepts
// an Executor so the importer keeps its single-run transaction.
type ImportWriter interface {
	UpsertImported(ctx context.Context, exec platformpg.Executor, tenantID, runID uuid.UUID, row ImportRow) (created bool, err error)
	RetireMissing(ctx context.Context, exec platformpg.Executor, tenantID uuid.UUID, seen []string) (int, error)
}

// CatalogInvalidator drops the public catalog snapshot after a mutation.
type CatalogInvalidator interface {
	Invalidate(tenantID uuid.UUID)
}

// Service is the application boundary for product writes and admin reads.
type Service struct {
	repo        Repository
	invalidator CatalogInvalidator
}

// NewService builds the product application service.
func NewService(repo Repository, invalidator CatalogInvalidator) *Service {
	return &Service{repo: repo, invalidator: invalidator}
}

// List returns a keyset page of products.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, filter ListFilter) (ListResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = 50
	} else if filter.Limit > 500 {
		filter.Limit = 500
	}
	return s.repo.List(ctx, tenantID, filter)
}

// Get returns one product.
func (s *Service) Get(ctx context.Context, tenantID, id uuid.UUID) (*Product, error) {
	return s.repo.Get(ctx, tenantID, id)
}

// Create validates and creates a product with its opening stock movement.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, input CreateInput, actor *uuid.UUID) (*Product, error) {
	input, err := normalizeCreate(input)
	if err != nil {
		return nil, err
	}
	productID := uuid.New()
	created, err := s.repo.Create(ctx, tenantID, input, productID, actor)
	if err != nil {
		return nil, err
	}
	s.invalidate(tenantID)
	return created, nil
}

// Update applies a partial change and returns the updated representation.
func (s *Service) Update(ctx context.Context, tenantID, id uuid.UUID, input UpdateInput, actor *uuid.UUID) (*Product, error) {
	if input.Status != nil && !input.Status.Valid() {
		return nil, invalid("invalid status %q", *input.Status)
	}
	if input.SKU != nil {
		trimmed := strings.TrimSpace(*input.SKU)
		if trimmed == "" {
			return nil, invalid("sku cannot be empty")
		}
		input.SKU = &trimmed
	}
	if input.Slug != nil {
		normalized := NormalizeSlug(*input.Slug)
		if normalized == "" {
			return nil, invalid("slug is not valid")
		}
		input.Slug = &normalized
	}
	if input.ImageAdjustments != nil {
		normalized, err := NormalizeImageAdjustments(input.ImageAdjustments)
		if err != nil {
			return nil, err
		}
		input.ImageAdjustments = normalized
	}
	if input.Availability != nil {
		switch *input.Availability {
		case "", "disponible", "reservado", "proximamente":
		default:
			return nil, invalid("invalid availability %q", *input.Availability)
		}
	}
	if input.WarrantyDays != nil && *input.WarrantyDays < 0 {
		return nil, invalid("warranty_days must be non-negative")
	}
	updated, err := s.repo.Update(ctx, tenantID, id, input, actor)
	if err != nil {
		return nil, err
	}
	s.invalidate(tenantID)
	return updated, nil
}

// UpdatePrice validates and records a manual price change.
func (s *Service) UpdatePrice(ctx context.Context, tenantID, id uuid.UUID, input PriceInput, actorUserID *uuid.UUID) (PriceChange, error) {
	if input.VES < 0 || input.BCV < 0 || input.USD < 0 {
		return PriceChange{}, invalid("prices must not be negative")
	}
	if input.Source == "" {
		input.Source = "admin"
	}
	change, err := s.repo.UpdatePrice(ctx, tenantID, id, Prices{
		VES: input.VES, BCV: input.BCV, USD: input.USD,
	}, input.Source, actorUserID)
	if err != nil {
		return PriceChange{}, err
	}
	s.invalidate(tenantID)
	return change, nil
}

func (s *Service) invalidate(tenantID uuid.UUID) {
	if s.invalidator != nil {
		s.invalidator.Invalidate(tenantID)
	}
}

// ImportService wraps the importer port for the source package.
type ImportService struct {
	writer ImportWriter
}

// NewImportService builds the import application service.
func NewImportService(writer ImportWriter) *ImportService {
	return &ImportService{writer: writer}
}

// UpsertImported creates or refreshes one imported product.
func (s *ImportService) UpsertImported(ctx context.Context, exec platformpg.Executor, tenantID, runID uuid.UUID, row ImportRow) (bool, error) {
	return s.writer.UpsertImported(ctx, exec, tenantID, runID, row)
}

// RetireMissing marks products absent from the latest successful read.
func (s *ImportService) RetireMissing(ctx context.Context, exec platformpg.Executor, tenantID uuid.UUID, seen []string) (int, error) {
	return s.writer.RetireMissing(ctx, exec, tenantID, seen)
}
