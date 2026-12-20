package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
)

func TestAuditCoversEveryMutationPath(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.createUser(t, "cashier@example.com", "counter password", auth.RoleCashier)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))
	cashier := cookieFrom(t, h.login(t, "cashier@example.com", "counter password"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)

	created := h.do(http.MethodPost, "/v1/products",
		`{"sku":"AUD-1","name":"Auditado","quantity":2,"price_usd_minor":500}`, owner, "")
	requireStatus(t, created, http.StatusCreated, "create product")
	var productBody map[string]any
	if err := json.Unmarshal(created.Body.Bytes(), &productBody); err != nil {
		t.Fatal(err)
	}
	productID := productBody["id"].(string)

	requireStatus(t, h.do(http.MethodPatch, "/v1/products/"+productID,
		`{"name":"Auditado v2"}`, owner, ""), http.StatusOK, "patch product")
	requireStatus(t, h.do(http.MethodPost, "/v1/products/"+productID+"/price",
		`{"price_usd_minor":700}`, owner, ""), http.StatusOK, "update price")
	requireStatus(t, h.do(http.MethodPost, "/v1/products/"+productID+"/stock-adjust",
		`{"delta":1,"reason":"audit"}`, cashier, ""), http.StatusOK, "stock adjust")
	requireStatus(t, h.do(http.MethodPost, "/v1/clients",
		`{"id_number":"V-AUD","name":"Cliente Auditoria"}`, cashier, ""), http.StatusCreated, "create client")

	invoice := h.do(http.MethodPost, "/v1/invoices",
		`{"idempotency_key":"audit-invoice","issued_at":"2026-11-07T10:00:00Z",`+
			`"currency":"USD","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":1}]}`, cashier, "")
	requireStatus(t, invoice, http.StatusCreated, "create invoice")
	var invoiceBody map[string]any
	if err := json.Unmarshal(invoice.Body.Bytes(), &invoiceBody); err != nil {
		t.Fatal(err)
	}
	invoiceID := invoiceBody["id"].(string)
	requireStatus(t, h.do(http.MethodPost, "/v1/invoices/"+invoiceID+"/void", "", owner, ""),
		http.StatusOK, "void invoice")

	auditList := requireListEnvelope(t, h.do(http.MethodGet, "/v1/audit?limit=100", "", owner, ""), "list audit")
	actions := map[string]bool{}
	for _, raw := range auditList["items"].([]any) {
		item := raw.(map[string]any)
		actions[item["action"].(string)] = true
	}
	for _, want := range []string{
		"product.create", "product.update", "product.price_change",
		"stock.adjust", "client.create", "invoice.create", "invoice.void",
	} {
		if !actions[want] {
			t.Errorf("audit log is missing action %q (got %v)", want, actions)
		}
	}
}

func TestAuditRecordsRequestIDAndIP(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/clients",
		strings.NewReader(`{"id_number":"V-REQ","name":"Cliente Request"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", "audit-request-1")
	req.AddCookie(owner)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	requireStatus(t, rec, http.StatusCreated, "client create")

	var requestID, ip string
	if err := h.pool.QueryRow(context.Background(), `
		SELECT COALESCE(request_id, ''), COALESCE(ip::text, '')
		  FROM audit_log
		 WHERE tenant_id = $1 AND action = 'client.create'
		 ORDER BY created_at DESC LIMIT 1`,
		uuid.MustParse(tenantID)).Scan(&requestID, &ip); err != nil {
		t.Fatal(err)
	}
	if requestID != "audit-request-1" {
		t.Fatalf("request_id = %q", requestID)
	}
	if ip == "" {
		t.Fatal("audit row has no IP")
	}
}
