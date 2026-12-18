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

const jsonContentType = "application/json; charset=utf-8"
const problemContentType = "application/problem+json; charset=utf-8"

func (h *harness) do(method, path, body string, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int, label string) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s: status = %d, want %d; body = %s", label, rec.Code, want, rec.Body.String())
	}
}

func requireContentType(t *testing.T, rec *httptest.ResponseRecorder, want, label string) {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != want {
		t.Errorf("%s: Content-Type = %q, want %q", label, got, want)
	}
}

func requireNoStore(t *testing.T, rec *httptest.ResponseRecorder, label string) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", label, got)
	}
}

func decodeObject(t *testing.T, rec *httptest.ResponseRecorder, label string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: decode body: %v; body = %s", label, err, rec.Body.String())
	}
	return body
}

func requireProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code, label string) {
	t.Helper()
	requireStatus(t, rec, status, label)
	requireContentType(t, rec, problemContentType, label)
	requireNoStore(t, rec, label)

	body := decodeObject(t, rec, label)
	if body["type"] != "about:blank" {
		t.Errorf("%s: type = %v, want about:blank", label, body["type"])
	}
	if body["code"] != code {
		t.Errorf("%s: code = %v, want %q", label, body["code"], code)
	}
	if got, ok := body["status"].(float64); !ok || int(got) != status {
		t.Errorf("%s: status field = %v, want %d", label, body["status"], status)
	}
	if _, ok := body["title"].(string); !ok {
		t.Errorf("%s: missing title", label)
	}
}

func requireListEnvelope(t *testing.T, rec *httptest.ResponseRecorder, label string) map[string]any {
	t.Helper()
	requireStatus(t, rec, http.StatusOK, label)
	requireContentType(t, rec, jsonContentType, label)
	requireNoStore(t, rec, label)

	body := decodeObject(t, rec, label)
	items, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("%s: items is %T, want array", label, body["items"])
	}
	_ = items
	return body
}

func TestContractProbesAndMetrics(t *testing.T) {
	h := newHarness(t)

	health := h.do(http.MethodGet, "/healthz", "", nil, "")
	requireStatus(t, health, http.StatusOK, "healthz")
	requireContentType(t, health, jsonContentType, "healthz")
	requireNoStore(t, health, "healthz")
	if health.Header().Get("X-Request-Id") == "" {
		t.Error("healthz: missing X-Request-Id")
	}
	if body := decodeObject(t, health, "healthz"); body["status"] != "ok" {
		t.Errorf("healthz: body = %v", body)
	}

	ready := h.do(http.MethodGet, "/readyz", "", nil, "")
	requireStatus(t, ready, http.StatusOK, "readyz")
	if body := decodeObject(t, ready, "readyz"); body["status"] != "ready" {
		t.Errorf("readyz: body = %v", body)
	}

	metrics := h.do(http.MethodGet, "/metrics", "", nil, "")
	requireStatus(t, metrics, http.StatusOK, "metrics")
	requireContentType(t, metrics, "text/plain; version=0.0.4; charset=utf-8", "metrics")
	requireNoStore(t, metrics, "metrics")
	if !strings.Contains(metrics.Body.String(), "fastcatalog_http_requests_total") {
		t.Error("metrics: missing fastcatalog_http_requests_total")
	}
}

func TestContractAuthFlow(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.createUser(t, "cashier@example.com", "counter password", auth.RoleCashier)

	requireProblem(t, h.do(http.MethodGet, "/v1/auth/me", "", nil, ""),
		http.StatusUnauthorized, "unauthorized", "anonymous me")

	badLogin := h.do(http.MethodPost, "/v1/auth/login",
		`{"email":"owner@example.com","password":"wrong"}`, nil, "")
	requireProblem(t, badLogin, http.StatusUnauthorized, "invalid_credentials", "bad login")

	login := h.do(http.MethodPost, "/v1/auth/login",
		`{"email":"owner@example.com","password":"correct horse battery"}`, nil, "")
	requireStatus(t, login, http.StatusOK, "login")
	requireContentType(t, login, jsonContentType, "login")
	requireNoStore(t, login, "login")
	cookie := cookieFrom(t, login)

	me := h.do(http.MethodGet, "/v1/auth/me", "", cookie, "")
	requireStatus(t, me, http.StatusOK, "me")
	if body := decodeObject(t, me, "me"); body["email"] != "owner@example.com" {
		t.Errorf("me: body = %v", body)
	}

	adminPing := h.do(http.MethodGet, "/v1/admin/ping", "", cookie, "")
	requireStatus(t, adminPing, http.StatusOK, "admin ping")

	cashierCookie := cookieFrom(t, h.do(http.MethodPost, "/v1/auth/login",
		`{"email":"cashier@example.com","password":"counter password"}`, nil, ""))
	requireProblem(t, h.do(http.MethodGet, "/v1/admin/ping", "", cashierCookie, ""),
		http.StatusForbidden, "forbidden", "cashier admin ping")

	logout := h.do(http.MethodPost, "/v1/auth/logout", "", cookie, "")
	requireStatus(t, logout, http.StatusNoContent, "logout")
}

func TestContractPublicCatalog(t *testing.T) {
	h := newHarness(t)
	h.seedProduct(t, "AAA-1", "Producto Uno", "ps4", 1250, 3)

	catalog := h.do(http.MethodGet, "/v1/public/catalog", "", nil, "")
	requireStatus(t, catalog, http.StatusOK, "public catalog")
	requireContentType(t, catalog, jsonContentType, "public catalog")
	if cache := catalog.Header().Get("Cache-Control"); !strings.Contains(cache, "s-maxage=60") {
		t.Errorf("public catalog: Cache-Control = %q", cache)
	}
	etag := catalog.Header().Get("ETag")
	if etag == "" {
		t.Fatal("public catalog: missing ETag")
	}
	body := decodeObject(t, catalog, "public catalog")
	for _, key := range []string{"version", "total", "items", "next_cursor"} {
		if _, ok := body[key]; !ok {
			t.Errorf("public catalog: missing %q", key)
		}
	}

	notModified := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/public/catalog", nil)
	notModified.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, notModified)
	requireStatus(t, rec, http.StatusNotModified, "public catalog 304")

	tenant := h.do(http.MethodGet, "/v1/public/tenant", "", nil, "")
	requireStatus(t, tenant, http.StatusOK, "public tenant")
	if tenant.Header().Get("ETag") == "" {
		t.Error("public tenant: missing ETag")
	}

	version := h.do(http.MethodGet, "/v1/public/version", "", nil, "")
	requireStatus(t, version, http.StatusOK, "public version")

	categories := h.do(http.MethodGet, "/v1/public/categories", "", nil, "")
	requireStatus(t, categories, http.StatusOK, "public categories")
	if body := decodeObject(t, categories, "public categories"); body["items"] == nil {
		t.Error("public categories: missing items")
	}

	product := h.do(http.MethodGet, "/v1/public/catalog/AAA-1", "", nil, "")
	requireStatus(t, product, http.StatusOK, "public product")
	if body := decodeObject(t, product, "public product"); body["sku"] != "AAA-1" {
		t.Errorf("public product: sku = %v", body["sku"])
	}

	requireProblem(t, h.do(http.MethodGet, "/v1/public/catalog/NOPE", "", nil, ""),
		http.StatusNotFound, "not_found", "public product missing")
}

func TestContractProductsAndStock(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.createUser(t, "cashier@example.com", "counter password", auth.RoleCashier)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))
	cashier := cookieFrom(t, h.login(t, "cashier@example.com", "counter password"))

	created := h.do(http.MethodPost, "/v1/products",
		`{"sku":"NEW-1","name":"Nuevo","quantity":4,"price_usd_minor":900}`, owner, "")
	requireStatus(t, created, http.StatusCreated, "create product")
	requireContentType(t, created, jsonContentType, "create product")
	requireNoStore(t, created, "create product")
	createdBody := decodeObject(t, created, "create product")
	productID, ok := createdBody["id"].(string)
	if !ok || productID == "" {
		t.Fatalf("create product: id = %v", createdBody["id"])
	}
	if location := created.Header().Get("Location"); location != "/v1/products/"+productID {
		t.Errorf("create product: Location = %q, want /v1/products/%s", location, productID)
	}

	list := h.do(http.MethodGet, "/v1/products", "", owner, "")
	listBody := requireListEnvelope(t, list, "list products")
	if _, ok := listBody["next_cursor"].(string); !ok {
		t.Error("list products: missing next_cursor")
	}

	get := h.do(http.MethodGet, "/v1/products/"+productID, "", owner, "")
	requireStatus(t, get, http.StatusOK, "get product")
	if body := decodeObject(t, get, "get product"); body["sku"] != "NEW-1" {
		t.Errorf("get product: sku = %v", body["sku"])
	}

	patched := h.do(http.MethodPatch, "/v1/products/"+productID, `{"name":"Renombrado"}`, owner, "")
	requireStatus(t, patched, http.StatusOK, "patch product")
	if body := decodeObject(t, patched, "patch product"); body["name"] != "Renombrado" {
		t.Errorf("patch product: body = %v", body)
	}

	renamed := h.do(http.MethodPatch, "/v1/products/"+productID, `{"sku":"NEW-2"}`, owner, "")
	requireStatus(t, renamed, http.StatusOK, "patch product sku")
	if body := decodeObject(t, renamed, "patch product sku"); body["sku"] != "NEW-2" {
		t.Errorf("patch product sku: body = %v", body)
	}

	price := h.do(http.MethodPost, "/v1/products/"+productID+"/price",
		`{"price_ves_minor":100,"price_bcv_minor":100,"price_usd_minor":1200}`, owner, "")
	requireStatus(t, price, http.StatusOK, "update price")
	if body := decodeObject(t, price, "update price"); body["after_usd_minor"] != float64(1200) {
		t.Errorf("update price: body = %v", body)
	}

	adjust := h.do(http.MethodPost, "/v1/products/"+productID+"/stock-adjust",
		`{"product_id":"`+productID+`","delta":2,"reason":"test"}`, cashier, "")
	requireStatus(t, adjust, http.StatusOK, "stock adjust")
	if body := decodeObject(t, adjust, "stock adjust"); body["after"] != float64(6) {
		t.Errorf("stock adjust: body = %v", body)
	}

	requireProblem(t, h.do(http.MethodPost, "/v1/products/"+productID+"/stock-adjust",
		`{"product_id":"`+uuid.NewString()+`","delta":1}`, cashier, ""),
		http.StatusBadRequest, "bad_request", "stock adjust path/body mismatch")

	movements := requireListEnvelope(t, h.do(http.MethodGet, "/v1/stock/movements", "", owner, ""), "list movements")
	if _, ok := movements["items"].([]any); !ok {
		t.Error("list movements: items is not an array")
	}

	requireProblem(t, h.do(http.MethodGet, "/v1/products/not-a-uuid", "", owner, ""),
		http.StatusBadRequest, "bad_request", "invalid product id")
	requireProblem(t, h.do(http.MethodGet, "/v1/products/"+uuid.NewString(), "", owner, ""),
		http.StatusNotFound, "not_found", "missing product")
	requireProblem(t, h.do(http.MethodPost, "/v1/products", `{"name":"sin sku"}`, owner, ""),
		http.StatusBadRequest, "bad_request", "product without sku")
	requireProblem(t, h.do(http.MethodPost, "/v1/products",
		`{"sku":"NOPE","name":"Nope"}`, cashier, ""),
		http.StatusForbidden, "forbidden", "cashier create product")
}

func TestContractClientsInvoicesAndFolios(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.createUser(t, "cashier@example.com", "counter password", auth.RoleCashier)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))
	cashier := cookieFrom(t, h.login(t, "cashier@example.com", "counter password"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)

	client := h.do(http.MethodPost, "/v1/clients",
		`{"id_number":"V-1","name":"Cliente Uno","phone":"555"}`, cashier, "")
	requireStatus(t, client, http.StatusCreated, "create client")
	clientBody := decodeObject(t, client, "create client")
	clientID, ok := clientBody["id"].(string)
	if !ok || clientID == "" {
		t.Fatalf("create client: id = %v", clientBody["id"])
	}
	if location := client.Header().Get("Location"); location != "/v1/clients/"+clientID {
		t.Errorf("create client: Location = %q", location)
	}

	requireStatus(t, h.do(http.MethodGet, "/v1/clients/"+clientID, "", owner, ""), http.StatusOK, "get client")
	requireStatus(t, h.do(http.MethodPatch, "/v1/clients/"+clientID,
		`{"phone":"556"}`, cashier, ""), http.StatusOK, "patch client")
	requireStatus(t, h.do(http.MethodPut, "/v1/clients/"+uuid.NewString(),
		`{"id_number":"V-PUT","name":"Cliente PUT"}`, cashier, ""), http.StatusOK, "put client")

	requireListEnvelope(t, h.do(http.MethodGet, "/v1/clients?q=Cliente", "", owner, ""), "list clients")

	invoice := h.do(http.MethodPost, "/v1/invoices",
		`{"folio":1,"idempotency_key":"contract-1","issued_at":"2026-11-07T10:00:00Z",`+
			`"currency":"USD","client":{"id_number":"V-1","name":"Cliente Uno"},`+
			`"items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":2}]}`, cashier, "")
	requireStatus(t, invoice, http.StatusCreated, "create invoice")
	invoiceBody := decodeObject(t, invoice, "create invoice")
	invoiceID, ok := invoiceBody["id"].(string)
	if !ok || invoiceID == "" {
		t.Fatalf("create invoice: id = %v", invoiceBody["id"])
	}
	if invoiceBody["total_minor"] != float64(2000) {
		t.Errorf("create invoice: total = %v", invoiceBody["total_minor"])
	}

	get := h.do(http.MethodGet, "/v1/invoices/"+invoiceID, "", owner, "")
	requireStatus(t, get, http.StatusOK, "get invoice")

	requireListEnvelope(t, h.do(http.MethodGet, "/v1/invoices", "", owner, ""), "list invoices")

	void := h.do(http.MethodPost, "/v1/invoices/"+invoiceID+"/void", "", owner, "")
	requireStatus(t, void, http.StatusOK, "void invoice")
	if body := decodeObject(t, void, "void invoice"); body["status"] != "void" {
		t.Errorf("void invoice: status = %v", body["status"])
	}

	next := h.do(http.MethodGet, "/v1/folios/next", "", owner, "")
	requireStatus(t, next, http.StatusOK, "next folio")
	if body := decodeObject(t, next, "next folio"); body["next_folio"] == nil {
		t.Error("next folio: missing next_folio")
	}

	deviceRec := h.do(http.MethodPost, "/v1/auth/device/register",
		`{"name":"contrato-folios","range_size":5}`, cashier, "")
	requireStatus(t, deviceRec, http.StatusCreated, "register folio device")
	deviceBody := decodeObject(t, deviceRec, "register folio device")
	deviceID, ok := deviceBody["device_id"].(string)
	if !ok || deviceID == "" {
		t.Fatalf("register folio device: device_id = %v", deviceBody["device_id"])
	}

	lease := h.do(http.MethodPost, "/v1/folios/lease",
		`{"device_id":"`+deviceID+`","size":5}`, owner, "")
	requireStatus(t, lease, http.StatusCreated, "lease folios")
	if body := decodeObject(t, lease, "lease folios"); body["start_folio"] == nil || body["end_folio"] == nil {
		t.Errorf("lease folios: body = %v", body)
	}

	returned := h.do(http.MethodPost, "/v1/folios/return", `{"device_id":"`+deviceID+`"}`, owner, "")
	requireStatus(t, returned, http.StatusNoContent, "return folios")

	requireProblem(t, h.do(http.MethodPost, "/v1/invoices",
		`{"idempotency_key":"contract-bad","items":[{"sku":"AAA-1","qty":0}]}`, cashier, ""),
		http.StatusBadRequest, "bad_request", "invoice with zero quantity")
	requireProblem(t, h.do(http.MethodGet, "/v1/invoices/"+uuid.NewString(), "", owner, ""),
		http.StatusNotFound, "not_found", "missing invoice")
	requireProblem(t, h.do(http.MethodPost, "/v1/clients", `{"name":""}`, cashier, ""),
		http.StatusBadRequest, "bad_request", "client without name")
	requireProblem(t, h.do(http.MethodGet, "/v1/clients/"+uuid.NewString(), "", owner, ""),
		http.StatusNotFound, "not_found", "missing client")
	requireProblem(t, h.do(http.MethodPost, "/v1/clients",
		`{"id_number":"V-1","name":"Duplicado"}`, cashier, ""),
		http.StatusConflict, "conflict", "duplicate client id number")
}

func TestContractSettingsAuditJobsAndSync(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.createUser(t, "cashier@example.com", "counter password", auth.RoleCashier)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))
	cashier := cookieFrom(t, h.login(t, "cashier@example.com", "counter password"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)

	settings := h.do(http.MethodGet, "/v1/settings", "", owner, "")
	requireStatus(t, settings, http.StatusOK, "get settings")
	if body := decodeObject(t, settings, "get settings"); body["sections"] == nil {
		t.Error("get settings: missing sections")
	}
	patchSettings := h.do(http.MethodPatch, "/v1/settings",
		`{"section":"storefront","value":{"enabled":true}}`, owner, "")
	requireStatus(t, patchSettings, http.StatusOK, "patch settings")
	postSettings := h.do(http.MethodPost, "/v1/settings",
		`{"section":"storefront","value":{"enabled":false}}`, owner, "")
	requireStatus(t, postSettings, http.StatusOK, "post settings alias")
	requireProblem(t, h.do(http.MethodPatch, "/v1/settings",
		`{"section":"not-a-section","value":{}}`, owner, ""),
		http.StatusBadRequest, "bad_request", "unknown settings section")

	requireListEnvelope(t, h.do(http.MethodGet, "/v1/audit", "", owner, ""), "list audit")
	requireListEnvelope(t, h.do(http.MethodGet, "/v1/jobs", "", owner, ""), "list jobs")

	enqueue := h.do(http.MethodPost, "/v1/jobs", `{"type":"stock.reconcile","payload":{}}`, owner, "")
	requireStatus(t, enqueue, http.StatusCreated, "enqueue job")
	jobBody := decodeObject(t, enqueue, "enqueue job")
	jobID, ok := jobBody["id"].(string)
	if !ok || jobID == "" {
		t.Fatalf("enqueue job: id = %v", jobBody["id"])
	}
	requireStatus(t, h.do(http.MethodGet, "/v1/jobs/"+jobID, "", owner, ""), http.StatusOK, "get job")
	filtered := requireListEnvelope(t, h.do(http.MethodGet, "/v1/jobs?type=stock.reconcile", "", owner, ""), "list jobs by type")
	if _, ok := filtered["next_cursor"].(string); !ok {
		t.Error("list jobs: missing next_cursor")
	}
	requireProblem(t, h.do(http.MethodPost, "/v1/jobs",
		`{"type":"cache.purge","payload":{"tags":"not-an-array"}}`, owner, ""),
		http.StatusBadRequest, "bad_request", "invalid job payload")
	requireProblem(t, h.do(http.MethodGet, "/v1/jobs/"+uuid.NewString(), "", owner, ""),
		http.StatusNotFound, "not_found", "missing job")
	requireProblem(t, h.do(http.MethodGet, "/v1/jobs", "", cashier, ""),
		http.StatusForbidden, "forbidden", "cashier list jobs")

	status := h.do(http.MethodGet, "/v1/sync/status", "", owner, "")
	requireStatus(t, status, http.StatusOK, "sync status")
	statusBody := decodeObject(t, status, "sync status")
	if _, ok := statusBody["runs"].([]any); !ok {
		t.Errorf("sync status: runs is %T, want array", statusBody["runs"])
	}
	if _, ok := statusBody["stock_drift"].(float64); !ok {
		t.Errorf("sync status: stock_drift is %T, want number", statusBody["stock_drift"])
	}

	deviceRec := h.do(http.MethodPost, "/v1/auth/device/register",
		`{"name":"contrato-1","range_size":5}`, cashier, "")
	requireStatus(t, deviceRec, http.StatusCreated, "register device")
	deviceBody := decodeObject(t, deviceRec, "register device")
	token, ok := deviceBody["token"].(string)
	if !ok || token == "" {
		t.Fatalf("register device: token = %v", deviceBody["token"])
	}

	heartbeat := h.do(http.MethodPost, "/v1/sync/heartbeat", `{}`, nil, token)
	requireStatus(t, heartbeat, http.StatusOK, "sync heartbeat")

	catalog := h.do(http.MethodGet, "/v1/sync/catalog", "", nil, token)
	requireStatus(t, catalog, http.StatusOK, "sync catalog")
	catalogBody := decodeObject(t, catalog, "sync catalog")
	for _, key := range []string{"version", "generated_at", "products"} {
		if _, ok := catalogBody[key]; !ok {
			t.Errorf("sync catalog: missing %q", key)
		}
	}

	requireProblem(t, h.do(http.MethodPost, "/v1/sync/batch", `{"items":[]}`, nil, token),
		http.StatusBadRequest, "bad_request", "empty sync batch")
	requireProblem(t, h.do(http.MethodGet, "/v1/sync/catalog", "", nil, "not-a-token"),
		http.StatusUnauthorized, "unauthorized", "invalid device token")
}

func TestContractUnknownRouteIsNotFound(t *testing.T) {
	h := newHarness(t)
	rec := h.do(http.MethodGet, "/v1/contract-does-not-exist", "", nil, "")
	requireStatus(t, rec, http.StatusNotFound, "unknown route")
}

func TestContractProductImageAdjustmentsMirror(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))

	created := h.do(http.MethodPost, "/v1/products",
		`{"sku":"ADJ-1","name":"Ajuste","quantity":1}`, owner, "")
	requireStatus(t, created, http.StatusCreated, "create product")
	productID, _ := decodeObject(t, created, "create product")["id"].(string)
	if productID == "" {
		t.Fatal("create product: missing id")
	}

	const fileID = "1AbCdEfGhIjKlMnOpQrStUvWxYz012345"
	adjustment := `{"image_adjustments":{"` + fileID + `":{"crop":{"x":0.1,"y":0.1,"w":0.5,"h":0.5},"filters":{"brightness":110,"contrast":100,"saturation":100}}}}`
	patched := h.do(http.MethodPatch, "/v1/products/"+productID, adjustment, owner, "")
	requireStatus(t, patched, http.StatusOK, "patch image adjustments")
	if body := decodeObject(t, patched, "patch image adjustments"); body["image_adjustments"] == nil {
		t.Errorf("patch image adjustments: body = %v", body)
	}

	public := h.do(http.MethodGet, "/v1/public/catalog/ADJ-1", "", nil, "")
	requireStatus(t, public, http.StatusOK, "public product after adjustment")
	publicBody := decodeObject(t, public, "public product after adjustment")
	adjustments, ok := publicBody["image_adjustments"].(map[string]any)
	if !ok || adjustments[fileID] == nil {
		t.Errorf("public image_adjustments = %v", publicBody["image_adjustments"])
	}

	// An application token carrying products:write is the storefront mirror
	// path; it must reach the same handler and audit with a NULL actor.
	const token = "fc_app_mirror_test_token" //nolint:gosec // fake test-only bearer token.
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO api_tokens (id, tenant_id, name, token_hash, scopes)
		VALUES ($1, $2, 'storefront', $3, '{products:write}')`,
		uuid.New(), uuid.MustParse(tenantID), auth.HashToken(token)); err != nil {
		t.Fatalf("seed api token: %v", err)
	}
	cleared := h.do(http.MethodPatch, "/v1/products/"+productID, `{"image_adjustments":{}}`, nil, token)
	requireStatus(t, cleared, http.StatusOK, "app-token clear adjustments")
	if body := decodeObject(t, cleared, "app-token clear adjustments"); body["image_adjustments"] != nil {
		t.Errorf("cleared image_adjustments = %v, want omitted", body["image_adjustments"])
	}

	// A token without the scope is rejected.
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO api_tokens (id, tenant_id, name, token_hash, scopes)
		VALUES ($1, $2, 'readonly', $3, '{short-links:write}')`,
		uuid.New(), uuid.MustParse(tenantID), auth.HashToken("fc_app_readonly_token")); err != nil {
		t.Fatalf("seed readonly token: %v", err)
	}
	requireProblem(t, h.do(http.MethodPatch, "/v1/products/"+productID, `{"name":"X"}`, nil, "fc_app_readonly_token"),
		http.StatusForbidden, "forbidden", "token without products:write")

	// Malformed adjustments are rejected instead of stored.
	bad := `{"image_adjustments":{"` + fileID + `":{"crop":{"x":0.1},"filters":{"brightness":100,"contrast":100,"saturation":100}}}}`
	requireProblem(t, h.do(http.MethodPatch, "/v1/products/"+productID, bad, owner, ""),
		http.StatusBadRequest, "bad_request", "malformed image adjustment")
}
