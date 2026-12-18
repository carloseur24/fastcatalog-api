package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/audit"
	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
	"github.com/carloseur24/fastcatalog-api/internal/platform/httpkit"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	"github.com/carloseur24/fastcatalog-api/internal/settings"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
)

func (s *server) invalidate(r *http.Request) {
	if s.deps.Catalog != nil {
		s.deps.Catalog.Invalidate(s.tenantID(r))
	}
}

// tenantID is the authenticated principal's tenant. Data handlers never read
// the configured tenant.
func (s *server) tenantID(r *http.Request) uuid.UUID {
	principal, _ := principalFrom(r.Context())
	return principal.TenantID
}

func (s *server) principal(r *http.Request) auth.Principal {
	principal, _ := principalFrom(r.Context())
	return principal
}

// ---- products ----

func (s *server) productService(w http.ResponseWriter, r *http.Request) (*product.Service, bool) {
	if s.deps.Products == nil {
		apierr.Write(w, r, apierr.Unavailable("unavailable", "products are not configured"))
		return nil, false
	}
	return s.deps.Products, true
}

func (s *server) productError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, product.ErrNotFound):
		apierr.Write(w, r, apierr.NotFound("not_found", "product not found"))
	case errors.Is(err, product.ErrInvalidInput):
		apierr.Write(w, r, apierr.Validation("bad_request", err.Error()))
	case errors.Is(err, product.ErrAlreadyExists):
		apierr.Write(w, r, apierr.Conflict("conflict", "product already exists"))
	default:
		s.fail(w, r, "product", err)
	}
}

func (s *server) listProducts(w http.ResponseWriter, r *http.Request) {
	service, ok := s.productService(w, r)
	if !ok {
		return
	}
	result, err := service.List(r.Context(), s.tenantID(r), product.ListFilter{
		Status: r.URL.Query().Get("status"),
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  httpkit.ParseLimit(r.URL.Query().Get("limit"), 50, 500),
	})
	if err != nil {
		s.productError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, listResponse[product.Product]{
		Items: result.Items, NextCursor: result.NextCursor,
	})
}

func (s *server) getProduct(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "product id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	service, ok := s.productService(w, r)
	if !ok {
		return
	}
	found, err := service.Get(r.Context(), s.tenantID(r), id)
	if err != nil {
		s.productError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, found)
}

func (s *server) patchProduct(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "product id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	var input product.UpdateInput
	if err := httpkit.DecodeJSON(w, r, &input); err != nil {
		apierr.Write(w, r, err)
		return
	}
	service, ok := s.productService(w, r)
	if !ok {
		return
	}
	principal := s.principal(r)
	// An application token has no user row; the audit FK requires NULL, not the
	// zero UUID.
	var actor *uuid.UUID
	if principal.UserID != uuid.Nil {
		actor = &principal.UserID
	}
	updated, err := service.Update(r.Context(), s.tenantID(r), id, input, actor)
	if err != nil {
		s.productError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, updated)
}

func (s *server) createProduct(w http.ResponseWriter, r *http.Request) {
	var input product.CreateInput
	if err := httpkit.DecodeJSON(w, r, &input); err != nil {
		apierr.Write(w, r, err)
		return
	}
	service, ok := s.productService(w, r)
	if !ok {
		return
	}
	principal := s.principal(r)
	created, err := service.Create(r.Context(), s.tenantID(r), input, &principal.UserID)
	if err != nil {
		s.productError(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/products/"+created.ID.String())
	httpkit.WriteJSON(w, http.StatusCreated, created)
}

func (s *server) updatePrice(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "product id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	var input product.PriceInput
	if err := httpkit.DecodeJSON(w, r, &input); err != nil {
		apierr.Write(w, r, err)
		return
	}
	service, ok := s.productService(w, r)
	if !ok {
		return
	}
	principal := s.principal(r)
	change, err := service.UpdatePrice(r.Context(), s.tenantID(r), id, input, &principal.UserID)
	if err != nil {
		s.productError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, change)
}

func (s *server) adjustStock(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "product id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}

	var body struct {
		ProductID *uuid.UUID `json:"product_id"`
		SKU       string     `json:"sku"`
		Delta     int        `json:"delta"`
		Reason    string     `json:"reason"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	if body.ProductID != nil && *body.ProductID != id {
		apierr.Write(w, r, apierr.Validation("bad_request", "product_id must match the path id"))
		return
	}
	if body.Delta == 0 {
		apierr.Write(w, r, apierr.Validation("bad_request", "delta must not be zero"))
		return
	}
	if body.Reason == "" {
		body.Reason = "manual_adjustment"
	}

	principal := s.principal(r)
	before, after, err := s.deps.Stock.Adjust(r.Context(), s.deps.Pool, s.tenantID(r), id, body.Delta, body.Reason, &principal.UserID)
	if err != nil {
		if errors.Is(err, stock.ErrProductNotFound) {
			apierr.Write(w, r, apierr.NotFound("not_found", "product not found"))
			return
		}
		s.fail(w, r, "adjust stock", err)
		return
	}
	s.invalidate(r)
	httpkit.WriteJSON(w, http.StatusOK, stockAdjustResponse{
		ProductID: id, Before: before, After: after,
	})
}

func (s *server) listMovements(w http.ResponseWriter, r *http.Request) {
	from, _ := httpkit.ParseTime(r.URL.Query().Get("from"))
	to, _ := httpkit.ParseTime(r.URL.Query().Get("to"))
	result, err := s.deps.Stock.ListMovements(r.Context(), s.deps.Pool, s.tenantID(r), stock.ListMovementsFilter{
		SKU:    r.URL.Query().Get("sku"),
		From:   from,
		To:     to,
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  httpkit.ParseLimit(r.URL.Query().Get("limit"), 50, 500),
	})
	if err != nil {
		s.fail(w, r, "list movements", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, listResponse[stock.MovementSummary]{
		Items: result.Items, NextCursor: result.NextCursor,
	})
}

// ---- clients ----

func (s *server) listClients(w http.ResponseWriter, r *http.Request) {
	result, err := s.deps.Billing.ListClients(r.Context(), s.tenantID(r), billing.ListClientsFilter{
		Query:  r.URL.Query().Get("q"),
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  httpkit.ParseLimit(r.URL.Query().Get("limit"), 100, 500),
	})
	if err != nil {
		s.fail(w, r, "list clients", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, listResponse[billing.ClientSummary]{
		Items: result.Items, NextCursor: result.NextCursor,
	})
}

func (s *server) createClient(w http.ResponseWriter, r *http.Request) {
	var body billing.ClientInput
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	principal := s.principal(r)
	client, err := s.deps.Billing.CreateClient(r.Context(), s.tenantID(r), body, &principal.UserID)
	if err != nil {
		s.clientError(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/clients/"+client.ID.String())
	httpkit.WriteJSON(w, http.StatusCreated, client)
}

func (s *server) getClient(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "client id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	client, err := s.deps.Billing.GetClient(r.Context(), s.tenantID(r), id)
	if err != nil {
		s.clientError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, client)
}

func (s *server) putClient(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "client id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	var body billing.ClientInput
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	principal := s.principal(r)
	client, err := s.deps.Billing.PutClient(r.Context(), s.tenantID(r), id, body, &principal.UserID)
	if err != nil {
		s.clientError(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/clients/"+client.ID.String())
	httpkit.WriteJSON(w, http.StatusOK, client)
}

func (s *server) patchClient(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "client id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	var body billing.ClientPatch
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	principal := s.principal(r)
	client, err := s.deps.Billing.PatchClient(r.Context(), s.tenantID(r), id, body, &principal.UserID)
	if err != nil {
		s.clientError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, client)
}

func (s *server) clientError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, billing.ErrNotFound):
		apierr.Write(w, r, apierr.NotFound("not_found", "client not found"))
	case errors.Is(err, billing.ErrInvalidInput):
		apierr.Write(w, r, apierr.Validation("bad_request", err.Error()))
	case errors.Is(err, billing.ErrAlreadyExists):
		apierr.Write(w, r, apierr.Conflict("conflict", "client already exists"))
	default:
		s.fail(w, r, "client", err)
	}
}

// ---- invoices ----

func (s *server) createInvoice(w http.ResponseWriter, r *http.Request) {
	var body billing.CreateInput
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	principal := s.principal(r)
	body.UserID = &principal.UserID
	body.DeviceID = nil
	if key := r.Header.Get("Idempotency-Key"); key != "" {
		body.IdempotencyKey = key
	}

	invoice, err := s.deps.Billing.Create(r.Context(), s.tenantID(r), body)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	s.invalidate(r)
	httpkit.WriteJSON(w, http.StatusCreated, invoice)
}

func (s *server) getInvoice(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "invoice id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	invoice, err := s.deps.Billing.Get(r.Context(), s.tenantID(r), id)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, invoice)
}

func (s *server) listInvoices(w http.ResponseWriter, r *http.Request) {
	from, _ := httpkit.ParseTime(r.URL.Query().Get("from"))
	to, _ := httpkit.ParseTime(r.URL.Query().Get("to"))
	result, err := s.deps.Billing.ListInvoices(r.Context(), s.tenantID(r), billing.ListInvoicesFilter{
		Status: r.URL.Query().Get("status"),
		From:   from,
		To:     to,
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  httpkit.ParseLimit(r.URL.Query().Get("limit"), 50, 500),
	})
	if err != nil {
		s.fail(w, r, "list invoices", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, listResponse[billing.InvoiceSummary]{
		Items: result.Items, NextCursor: result.NextCursor,
	})
}

func (s *server) voidInvoice(w http.ResponseWriter, r *http.Request) {
	id, err := httpkit.ParseUUID(r.PathValue("id"), "invoice id")
	if err != nil {
		apierr.Write(w, r, err)
		return
	}
	principal := s.principal(r)
	invoice, err := s.deps.Billing.Void(r.Context(), s.tenantID(r), id, &principal.UserID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	s.invalidate(r)
	httpkit.WriteJSON(w, http.StatusOK, invoice)
}

// ---- folios ----

func (s *server) nextFolio(w http.ResponseWriter, r *http.Request) {
	next, err := s.deps.Billing.NextFolio(r.Context(), s.tenantID(r))
	if err != nil {
		s.fail(w, r, "next folio", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, nextFolioResponse{NextFolio: next})
}

func (s *server) leaseFolios(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID uuid.UUID `json:"device_id"`
		Size     int       `json:"size"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	if body.DeviceID == uuid.Nil {
		apierr.Write(w, r, apierr.Validation("bad_request", "device_id is required"))
		return
	}
	if body.Size == 0 {
		body.Size = 100
	}

	start, end, err := s.deps.Billing.Lease(r.Context(), s.tenantID(r), body.DeviceID, body.Size)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	httpkit.WriteJSON(w, http.StatusCreated, leaseResponse{StartFolio: start, EndFolio: end})
}

func (s *server) returnFolios(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID uuid.UUID `json:"device_id"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}

	err := s.deps.Billing.Return(r.Context(), s.tenantID(r), body.DeviceID)
	if err != nil {
		s.billingError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- settings ----

func (s *server) getSettings(w http.ResponseWriter, r *http.Request) {
	principal := s.principal(r)
	sections, err := s.deps.Settings.Get(r.Context(), s.tenantID(r), principal.Role)
	if err != nil {
		s.fail(w, r, "get settings", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, sectionsResponse{Sections: sections})
}

func (s *server) patchSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Section string          `json:"section"`
		Value   json.RawMessage `json:"value"`
	}
	if err := httpkit.DecodeJSON(w, r, &body); err != nil {
		apierr.Write(w, r, err)
		return
	}
	if body.Section == "" || len(body.Value) == 0 {
		apierr.Write(w, r, apierr.Validation("bad_request", "section and value are required"))
		return
	}
	principal := s.principal(r)
	stored, err := s.deps.Settings.Patch(r.Context(), s.tenantID(r), body.Section, body.Value, principal.Role)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrForbidden):
			apierr.Write(w, r, apierr.Forbidden("forbidden", err.Error()))
		case errors.Is(err, settings.ErrInvalidSection), errors.Is(err, settings.ErrInvalidValue):
			apierr.Write(w, r, apierr.Validation("bad_request", err.Error()))
		default:
			s.fail(w, r, "patch settings", err)
		}
		return
	}
	s.invalidate(r)
	httpkit.WriteJSON(w, http.StatusOK, settingResponse{Section: body.Section, Value: stored})
}

// ---- audit ----

func (s *server) listAudit(w http.ResponseWriter, r *http.Request) {
	result, err := s.deps.Audit.List(r.Context(), s.tenantID(r), audit.ListFilter{
		Action: r.URL.Query().Get("action"),
		Entity: r.URL.Query().Get("entity"),
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  httpkit.ParseLimit(r.URL.Query().Get("limit"), 100, 500),
	})
	if err != nil {
		s.fail(w, r, "list audit", err)
		return
	}
	httpkit.WriteJSON(w, http.StatusOK, listResponse[audit.ListItem]{
		Items: result.Items, NextCursor: result.NextCursor,
	})
}

// ---- helpers ----

// fail maps err to a problem response. *apierr.Error values keep their kind;
// anything else becomes a logged internal error.
func (s *server) fail(w http.ResponseWriter, r *http.Request, what string, err error) {
	var apiErr *apierr.Error
	if errors.As(err, &apiErr) {
		apierr.Write(w, r, apiErr)
		return
	}
	apierr.Write(w, r, apierr.Internal(what, err))
}

func (s *server) billingError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, billing.ErrNotFound):
		apierr.Write(w, r, apierr.NotFound("not_found", err.Error()))
	case errors.Is(err, billing.ErrInvalidFolio), errors.Is(err, billing.ErrInvalidInput):
		apierr.Write(w, r, apierr.Validation("bad_request", err.Error()))
	case errors.Is(err, billing.ErrNoFolios):
		apierr.Write(w, r, apierr.Conflict("no_folios", err.Error()))
	default:
		s.fail(w, r, "billing", err)
	}
}
