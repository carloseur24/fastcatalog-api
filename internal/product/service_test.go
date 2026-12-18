package product

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

type fakeRepo struct {
	listResult   ListResult
	listErr      error
	getResult    *Product
	getErr       error
	createResult *Product
	createErr    error
	updateResult *Product
	updateErr    error
	priceResult  PriceChange
	priceErr     error

	createCalls int
	updateCalls int
	priceCalls  int
	listFilter  ListFilter
	createInput CreateInput
	updateInput UpdateInput
}

func (f *fakeRepo) List(_ context.Context, _ uuid.UUID, filter ListFilter) (ListResult, error) {
	f.listFilter = filter
	return f.listResult, f.listErr
}

func (f *fakeRepo) Get(_ context.Context, _, _ uuid.UUID) (*Product, error) {
	return f.getResult, f.getErr
}

func (f *fakeRepo) Create(_ context.Context, _ uuid.UUID, input CreateInput, _ uuid.UUID, _ *uuid.UUID) (*Product, error) {
	f.createCalls++
	f.createInput = input
	return f.createResult, f.createErr
}

func (f *fakeRepo) Update(_ context.Context, _, _ uuid.UUID, input UpdateInput, _ *uuid.UUID) (*Product, error) {
	f.updateCalls++
	f.updateInput = input
	return f.updateResult, f.updateErr
}

func (f *fakeRepo) UpdatePrice(_ context.Context, _, _ uuid.UUID, _ Prices, _ string, _ *uuid.UUID) (PriceChange, error) {
	f.priceCalls++
	return f.priceResult, f.priceErr
}

type fakeInvalidator struct {
	tenants []uuid.UUID
}

func (f *fakeInvalidator) Invalidate(tenantID uuid.UUID) {
	f.tenants = append(f.tenants, tenantID)
}

func TestCreateValidatesRequiredFields(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)
	tenant := uuid.New()

	for _, input := range []CreateInput{
		{Name: "sin sku"},
		{SKU: "SKU-1"},
		{SKU: "SKU-1", Name: "Producto", PriceUSDMinor: -1},
	} {
		if _, err := service.Create(context.Background(), tenant, input, nil); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("Create(%+v) err = %v, want ErrInvalidInput", input, err)
		}
	}
	if repo.createCalls != 0 {
		t.Fatalf("repository was called %d times for invalid input", repo.createCalls)
	}
}

func TestCreateDefaultsUnitAndInvalidates(t *testing.T) {
	created := &Product{ID: uuid.New(), SKU: "SKU-1", Name: "Producto", Unit: "unidad"}
	repo := &fakeRepo{createResult: created}
	invalidator := &fakeInvalidator{}
	service := NewService(repo, invalidator)
	tenant := uuid.New()

	got, err := service.Create(context.Background(), tenant, CreateInput{SKU: " SKU-1 ", Name: " Producto "}, nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got != created {
		t.Fatalf("Create returned %+v", got)
	}
	if len(invalidator.tenants) != 1 || invalidator.tenants[0] != tenant {
		t.Fatalf("invalidator calls = %v", invalidator.tenants)
	}
}

func TestUpdateRejectsUnknownStatus(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)
	status := Status("archived")
	_, err := service.Update(context.Background(), uuid.New(), uuid.New(), UpdateInput{Status: &status}, nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	if repo.updateCalls != 0 {
		t.Fatal("repository was called for an invalid status")
	}
}

func TestUpdateReturnsRepresentationAndInvalidates(t *testing.T) {
	updated := &Product{ID: uuid.New(), Name: "Nuevo"}
	repo := &fakeRepo{updateResult: updated}
	invalidator := &fakeInvalidator{}
	service := NewService(repo, invalidator)
	name := "Nuevo"

	got, err := service.Update(context.Background(), uuid.New(), uuid.New(), UpdateInput{Name: &name}, nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got != updated {
		t.Fatalf("Update returned %+v", got)
	}
	if len(invalidator.tenants) != 1 {
		t.Fatalf("invalidator calls = %v", invalidator.tenants)
	}
}

func TestUpdatePriceRejectsNegativePrices(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)
	_, err := service.UpdatePrice(context.Background(), uuid.New(), uuid.New(),
		PriceInput{VES: -1}, nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	if repo.priceCalls != 0 {
		t.Fatal("repository was called for invalid prices")
	}
}

func TestUpdatePriceDefaultsSource(t *testing.T) {
	repo := &fakeRepo{priceResult: PriceChange{BeforeUSDMinor: 100, AfterUSDMinor: 200}}
	invalidator := &fakeInvalidator{}
	service := NewService(repo, invalidator)

	change, err := service.UpdatePrice(context.Background(), uuid.New(), uuid.New(),
		PriceInput{USD: 200}, nil)
	if err != nil {
		t.Fatalf("UpdatePrice: %v", err)
	}
	if change.AfterUSDMinor != 200 {
		t.Fatalf("change = %+v", change)
	}
	if len(invalidator.tenants) != 1 {
		t.Fatalf("invalidator calls = %v", invalidator.tenants)
	}
}

func TestListClampsLimit(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)

	if _, err := service.List(context.Background(), uuid.New(), ListFilter{Limit: 0}); err != nil {
		t.Fatal(err)
	}
	if repo.listFilter.Limit != 50 {
		t.Fatalf("limit = %d, want 50", repo.listFilter.Limit)
	}
	if _, err := service.List(context.Background(), uuid.New(), ListFilter{Limit: 9999}); err != nil {
		t.Fatal(err)
	}
	if repo.listFilter.Limit != 500 {
		t.Fatalf("limit = %d, want 500", repo.listFilter.Limit)
	}
}

func TestCreateNormalizesSlug(t *testing.T) {
	repo := &fakeRepo{createResult: &Product{ID: uuid.New()}}
	service := NewService(repo, nil)

	if _, err := service.Create(context.Background(), uuid.New(), CreateInput{
		SKU: "PS3-1", Name: "PlayStation 3", Slug: " PlayStation 3 Slim ",
	}, nil); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if repo.createInput.Slug != "playstation-3-slim" {
		t.Fatalf("slug = %q, want playstation-3-slim", repo.createInput.Slug)
	}
}

func TestCreateRejectsUnusableSlug(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)

	_, err := service.Create(context.Background(), uuid.New(), CreateInput{
		SKU: "PS3-1", Name: "PlayStation 3", Slug: "???",
	}, nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	if repo.createCalls != 0 {
		t.Fatal("repository was called for an invalid slug")
	}
}

func TestUpdateNormalizesSlug(t *testing.T) {
	repo := &fakeRepo{updateResult: &Product{ID: uuid.New()}}
	service := NewService(repo, nil)
	slug := " PS3 Slim "

	if _, err := service.Update(context.Background(), uuid.New(), uuid.New(), UpdateInput{Slug: &slug}, nil); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if repo.updateInput.Slug == nil || *repo.updateInput.Slug != "ps3-slim" {
		t.Fatalf("slug = %v, want ps3-slim", repo.updateInput.Slug)
	}
}

func TestUpdateRejectsUnusableSlug(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)
	slug := "???"

	_, err := service.Update(context.Background(), uuid.New(), uuid.New(), UpdateInput{Slug: &slug}, nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	if repo.updateCalls != 0 {
		t.Fatal("repository was called for an invalid slug")
	}
}

func TestNotFoundPropagates(t *testing.T) {
	repo := &fakeRepo{getErr: ErrNotFound}
	service := NewService(repo, nil)
	_, err := service.Get(context.Background(), uuid.New(), uuid.New())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestUpdateNormalizesImageAdjustments(t *testing.T) {
	repo := &fakeRepo{updateResult: &Product{ID: uuid.New()}}
	service := NewService(repo, nil)

	_, err := service.Update(context.Background(), uuid.New(), uuid.New(), UpdateInput{
		ImageAdjustments: map[string]any{
			testFileID: map[string]any{
				"crop":    map[string]any{"x": -1.0, "y": 2.0, "w": 3.0, "h": 0.0},
				"filters": map[string]any{"brightness": 0.0, "contrast": 500.0, "saturation": -5.0},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	entry := repo.updateInput.ImageAdjustments[testFileID].(map[string]any)
	crop := entry["crop"].(map[string]any)
	if crop["x"] != 0.0 || crop["y"] != 0.95 || crop["w"] != 1.0 || crop["h"] != MinCropSize {
		t.Errorf("crop = %+v", crop)
	}
	filters := entry["filters"].(map[string]any)
	if filters["brightness"] != 50.0 || filters["contrast"] != 150.0 || filters["saturation"] != 0.0 {
		t.Errorf("filters = %+v", filters)
	}
}

func TestUpdateRejectsMalformedImageAdjustments(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)

	_, err := service.Update(context.Background(), uuid.New(), uuid.New(), UpdateInput{
		ImageAdjustments: map[string]any{"short": map[string]any{}},
	}, nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
	if repo.updateCalls != 0 {
		t.Fatal("repository was called for malformed adjustments")
	}
}

func TestUpdateRejectsInvalidAvailabilityAndWarranty(t *testing.T) {
	repo := &fakeRepo{}
	service := NewService(repo, nil)

	badAvailability := "vendido"
	if _, err := service.Update(context.Background(), uuid.New(), uuid.New(),
		UpdateInput{Availability: &badAvailability}, nil); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("availability err = %v, want ErrInvalidInput", err)
	}

	negativeWarranty := -1
	if _, err := service.Update(context.Background(), uuid.New(), uuid.New(),
		UpdateInput{WarrantyDays: &negativeWarranty}, nil); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("warranty err = %v, want ErrInvalidInput", err)
	}
	if repo.updateCalls != 0 {
		t.Fatal("repository was called for invalid input")
	}
}

func TestUpdateRejectsBlankSKUAndTrimsIt(t *testing.T) {
	repo := &fakeRepo{updateResult: &Product{ID: uuid.New()}}
	service := NewService(repo, nil)

	blank := "  "
	if _, err := service.Update(context.Background(), uuid.New(), uuid.New(),
		UpdateInput{SKU: &blank}, nil); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("blank sku err = %v, want ErrInvalidInput", err)
	}

	padded := "  PS4-PRO  "
	if _, err := service.Update(context.Background(), uuid.New(), uuid.New(),
		UpdateInput{SKU: &padded}, nil); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if repo.updateInput.SKU == nil || *repo.updateInput.SKU != "PS4-PRO" {
		t.Errorf("sku = %v, want PS4-PRO", repo.updateInput.SKU)
	}
}
