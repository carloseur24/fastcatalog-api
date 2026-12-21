// Package billing owns invoice, client and folio application rules. SQL lives
// in the postgres adapter.
package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Sentinel errors mapped to HTTP status codes.
var (
	ErrNotFound      = errors.New("not found")
	ErrInvalidFolio  = errors.New("invalid folio")
	ErrNoFolios      = errors.New("no folios available")
	ErrInvalidInput  = errors.New("invalid input")
	ErrAlreadyExists = errors.New("already exists")
)

// LineInput is one requested invoice line.
type LineInput struct {
	SKU            string `json:"sku"`
	Name           string `json:"name"`
	UnitPriceMinor int64  `json:"unit_price_minor"`
	Qty            int    `json:"qty"`
}

// ClientInput is the client snapshot carried by a bill.
type ClientInput struct {
	IDNumber string `json:"id_number"`
	Name     string `json:"name"`
	Phone    string `json:"phone"`
	Address  string `json:"address"`
	Email    string `json:"email"`
}

// CreateInput is a sale.
type CreateInput struct {
	Folio          *int           `json:"folio"`
	DeviceID       *uuid.UUID     `json:"device_id"`
	UserID         *uuid.UUID     `json:"user_id"`
	Client         *ClientInput   `json:"client"`
	Items          []LineInput    `json:"items"`
	Currency       string         `json:"currency"`
	RateSnapshot   *float64       `json:"rate_snapshot"`
	IssuedAt       time.Time      `json:"issued_at"`
	IdempotencyKey string         `json:"idempotency_key"`
	Receipt        map[string]any `json:"receipt"`
}

// Line is a stored invoice line.
type Line struct {
	Position       int        `json:"position"`
	ProductID      *uuid.UUID `json:"product_id,omitempty"`
	SKU            string     `json:"sku"`
	Name           string     `json:"name"`
	UnitPriceMinor int64      `json:"unit_price_minor"`
	Qty            int        `json:"qty"`
	LineTotalMinor int64      `json:"line_total_minor"`
}

// Invoice is the API representation of a bill.
type Invoice struct {
	ID               uuid.UUID      `json:"id"`
	Folio            int            `json:"folio"`
	Status           string         `json:"status"`
	StockStatus      string         `json:"stock_status"`
	Oversold         bool           `json:"oversold"`
	Currency         string         `json:"currency"`
	SubtotalMinor    int64          `json:"subtotal_minor"`
	TotalMinor       int64          `json:"total_minor"`
	RateSnapshot     *float64       `json:"rate_snapshot,omitempty"`
	IssuedAt         time.Time      `json:"issued_at"`
	ClientSnapshot   map[string]any `json:"client_snapshot"`
	Lines            []Line         `json:"lines"`
	IdempotencyKey   string         `json:"idempotency_key,omitempty"`
	ClockSkewSeconds *int           `json:"clock_skew_seconds,omitempty"`
}

// Repository is the persistence port for the billing application.
type Repository interface {
	Create(ctx context.Context, tenantID uuid.UUID, input CreateInput) (*Invoice, bool, error)
	Void(ctx context.Context, tenantID, invoiceID uuid.UUID, actorUserID, actorDeviceID *uuid.UUID) (*Invoice, error)
	Get(ctx context.Context, tenantID, invoiceID uuid.UUID) (*Invoice, error)
	ListInvoices(ctx context.Context, tenantID uuid.UUID, filter ListInvoicesFilter) (ListInvoicesResult, error)

	CreateClient(ctx context.Context, tenantID uuid.UUID, input ClientInput, actor *uuid.UUID) (*Client, error)
	PutClient(ctx context.Context, tenantID, id uuid.UUID, input ClientInput, actor *uuid.UUID) (*Client, error)
	PatchClient(ctx context.Context, tenantID, id uuid.UUID, patch ClientPatch, actor *uuid.UUID) (*Client, error)
	GetClient(ctx context.Context, tenantID, id uuid.UUID) (*Client, error)
	ListClients(ctx context.Context, tenantID uuid.UUID, filter ListClientsFilter) (ListClientsResult, error)

	NextFolio(ctx context.Context, tenantID uuid.UUID) (int, error)
	Lease(ctx context.Context, tenantID, deviceID uuid.UUID, size int) (int, int, error)
	Return(ctx context.Context, tenantID, deviceID uuid.UUID) error
	ReclaimExpired(ctx context.Context, tenantID uuid.UUID) (int, error)
}

// Service is the billing application service.
type Service struct {
	repo Repository
}

// NewService builds the billing service.
func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

const (
	maxInvoiceLines = 100
	maxLineQty      = 1000
	maxInvoiceTotal = int64(1_000_000_000_00) // 1e11 minor units
)

func validateInput(input CreateInput) error {
	if len(input.Items) == 0 {
		return fmt.Errorf("%w: at least one line is required", ErrInvalidInput)
	}
	if len(input.Items) > maxInvoiceLines {
		return fmt.Errorf("%w: at most %d lines are allowed", ErrInvalidInput, maxInvoiceLines)
	}
	if input.IdempotencyKey == "" {
		return fmt.Errorf("%w: idempotency_key is required", ErrInvalidInput)
	}
	if input.Currency != "USD" && input.Currency != "VES" {
		return fmt.Errorf("%w: currency must be USD or VES", ErrInvalidInput)
	}
	var total int64
	for _, item := range input.Items {
		if item.Qty <= 0 || item.Qty > maxLineQty {
			return fmt.Errorf("%w: qty must be between 1 and %d", ErrInvalidInput, maxLineQty)
		}
		if item.UnitPriceMinor < 0 {
			return fmt.Errorf("%w: unit price must not be negative", ErrInvalidInput)
		}
		if item.UnitPriceMinor > maxInvoiceTotal/int64(item.Qty) {
			return fmt.Errorf("%w: invoice total exceeds the maximum", ErrInvalidInput)
		}
		lineTotal := item.UnitPriceMinor * int64(item.Qty)
		if total > maxInvoiceTotal-lineTotal {
			return fmt.Errorf("%w: invoice total exceeds the maximum", ErrInvalidInput)
		}
		total += lineTotal
	}
	return nil
}

// Create writes a sale and returns the stored invoice.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, input CreateInput) (*Invoice, error) {
	invoice, _, err := s.CreateWithResult(ctx, tenantID, input)
	return invoice, err
}

// CreateWithResult is Create plus the duplicate flag used by the sync protocol.
// The device is authoritative for the price and name it charged offline; the
// server recomputes totals and enforces the bounds.
func (s *Service) CreateWithResult(ctx context.Context, tenantID uuid.UUID, input CreateInput) (*Invoice, bool, error) {
	if input.Currency == "" {
		input.Currency = "USD"
	}
	if input.IssuedAt.IsZero() {
		input.IssuedAt = time.Now().UTC()
	}
	if err := validateInput(input); err != nil {
		return nil, false, err
	}
	return s.repo.Create(ctx, tenantID, input)
}

// Void reverses a sale's stock and marks the invoice void. Idempotent.
func (s *Service) Void(ctx context.Context, tenantID, invoiceID uuid.UUID, actor *uuid.UUID) (*Invoice, error) {
	return s.repo.Void(ctx, tenantID, invoiceID, actor, nil)
}

// VoidWithActors is Void with an optional device actor for offline voids.
func (s *Service) VoidWithActors(ctx context.Context, tenantID, invoiceID uuid.UUID, actorUserID, actorDeviceID *uuid.UUID) (*Invoice, error) {
	return s.repo.Void(ctx, tenantID, invoiceID, actorUserID, actorDeviceID)
}

// Get loads one invoice with its lines.
func (s *Service) Get(ctx context.Context, tenantID, invoiceID uuid.UUID) (*Invoice, error) {
	return s.repo.Get(ctx, tenantID, invoiceID)
}

// ListInvoices reads a keyset page of invoices.
func (s *Service) ListInvoices(ctx context.Context, tenantID uuid.UUID, filter ListInvoicesFilter) (ListInvoicesResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	return s.repo.ListInvoices(ctx, tenantID, filter)
}

// ListClients reads a keyset page of clients.
func (s *Service) ListClients(ctx context.Context, tenantID uuid.UUID, filter ListClientsFilter) (ListClientsResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = 100
	}
	return s.repo.ListClients(ctx, tenantID, filter)
}

// GetClient reads one client.
func (s *Service) GetClient(ctx context.Context, tenantID, id uuid.UUID) (*Client, error) {
	return s.repo.GetClient(ctx, tenantID, id)
}

// CreateClient inserts a client.
func (s *Service) CreateClient(ctx context.Context, tenantID uuid.UUID, input ClientInput, actor *uuid.UUID) (*Client, error) {
	if input.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	return s.repo.CreateClient(ctx, tenantID, input, actor)
}

// PutClient upserts a client with a caller-supplied id.
func (s *Service) PutClient(ctx context.Context, tenantID, id uuid.UUID, input ClientInput, actor *uuid.UUID) (*Client, error) {
	if input.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	return s.repo.PutClient(ctx, tenantID, id, input, actor)
}

// PatchClient applies a partial client update.
func (s *Service) PatchClient(ctx context.Context, tenantID, id uuid.UUID, patch ClientPatch, actor *uuid.UUID) (*Client, error) {
	return s.repo.PatchClient(ctx, tenantID, id, patch, actor)
}

// NextFolio returns the next unallocated pool folio.
func (s *Service) NextFolio(ctx context.Context, tenantID uuid.UUID) (int, error) {
	return s.repo.NextFolio(ctx, tenantID)
}

// Lease carves a folio range out of the tenant pool for a device.
func (s *Service) Lease(ctx context.Context, tenantID, deviceID uuid.UUID, size int) (int, int, error) {
	if size <= 0 || size > 1000 {
		return 0, 0, fmt.Errorf("%w: range size must be between 1 and 1000", ErrInvalidInput)
	}
	return s.repo.Lease(ctx, tenantID, deviceID, size)
}

// Return marks a device range returned.
func (s *Service) Return(ctx context.Context, tenantID, deviceID uuid.UUID) error {
	return s.repo.Return(ctx, tenantID, deviceID)
}

// ReclaimExpired releases device ranges whose lease expired.
func (s *Service) ReclaimExpired(ctx context.Context, tenantID uuid.UUID) (int, error) {
	return s.repo.ReclaimExpired(ctx, tenantID)
}
