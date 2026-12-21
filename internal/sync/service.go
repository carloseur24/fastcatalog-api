// Package sync owns the offline device batch protocol.
package sync

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
)

// Item is one device outbox command.
type Item struct {
	Action    string              `json:"action"`
	Invoice   billing.CreateInput `json:"invoice"`
	InvoiceID *uuid.UUID          `json:"invoice_id"`
}

// Result is the per-item outcome. The status vocabulary is part of the wire
// contract: accepted, duplicate, folio_conflict, rejected.
type Result struct {
	Index          int        `json:"index"`
	IdempotencyKey string     `json:"idempotency_key,omitempty"`
	Status         string     `json:"status"`
	InvoiceID      *uuid.UUID `json:"invoice_id,omitempty"`
	Error          string     `json:"error,omitempty"`
}

// Service applies batches one item at a time; one bad bill cannot roll back the
// rest of the batch.
type Service struct {
	billing *billing.Service
}

// NewService builds the sync application service.
func NewService(billingService *billing.Service) *Service {
	return &Service{billing: billingService}
}

// Batch applies every item and returns one result per item.
func (s *Service) Batch(ctx context.Context, tenantID uuid.UUID, principal auth.Principal, items []Item) []Result {
	results := make([]Result, 0, len(items))
	for index, item := range items {
		results = append(results, s.apply(ctx, index, tenantID, principal, item))
	}
	return results
}

func (s *Service) apply(ctx context.Context, index int, tenantID uuid.UUID, principal auth.Principal, item Item) Result {
	result := Result{Index: index, IdempotencyKey: item.Invoice.IdempotencyKey}

	switch item.Action {
	case "", "invoice":
		if item.Invoice.IdempotencyKey == "" {
			result.Status = "rejected"
			result.Error = "idempotency_key is required"
			return result
		}
		invoice := item.Invoice
		invoice.DeviceID = principal.DeviceID
		invoice.UserID = &principal.UserID

		created, duplicate, err := s.billing.CreateWithResult(ctx, tenantID, invoice)
		switch {
		case duplicate && err == nil:
			result.Status = "duplicate"
		case err == nil:
			result.Status = "accepted"
		default:
			result.Status, result.Error = itemStatus(err)
		}
		if created != nil {
			result.InvoiceID = &created.ID
		}

	case "void":
		if item.InvoiceID == nil {
			result.Status = "rejected"
			result.Error = "invoice_id is required"
			return result
		}
		invoice, err := s.billing.VoidWithActors(ctx, tenantID, *item.InvoiceID, &principal.UserID, principal.DeviceID)
		if errors.Is(err, billing.ErrNotFound) {
			result.Status = "rejected"
			result.Error = "invoice not found"
			return result
		}
		result.Status, result.Error = itemStatus(err)
		if invoice != nil {
			result.InvoiceID = &invoice.ID
		}

	default:
		result.Status = "rejected"
		result.Error = "unknown action"
	}
	return result
}

func itemStatus(err error) (status, message string) {
	switch {
	case err == nil:
		return "accepted", ""
	case errors.Is(err, billing.ErrInvalidFolio):
		return "folio_conflict", err.Error()
	case errors.Is(err, billing.ErrInvalidInput), apierr.Is(err, apierr.KindValidation):
		return "rejected", err.Error()
	default:
		return "rejected", "internal error"
	}
}
