package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	syncsvc "github.com/carloseur24/fastcatalog-api/internal/sync"
)

func (h *harness) post(path, body string, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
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

func (h *harness) getWithBearer(path, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func (h *harness) registerDevice(t *testing.T, cookie *http.Cookie, name string) (uuid.UUID, string, int, int) {
	t.Helper()
	rec := h.post("/v1/auth/device/register",
		`{"name":"`+name+`","range_size":10}`, cookie, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("register device = %d: %s", rec.Code, rec.Body.String())
	}

	var body struct {
		DeviceID   uuid.UUID `json:"device_id"`
		Token      string    `json:"token"`
		FolioStart int       `json:"folio_start"`
		FolioEnd   int       `json:"folio_end"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode device: %v", err)
	}
	return body.DeviceID, body.Token, body.FolioStart, body.FolioEnd
}

func itoa(value int) string { return strconv.Itoa(value) }

func TestDeviceRegistrationLeasesAFolioRange(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))

	deviceID, token, start, end := h.registerDevice(t, cookie, "mostrador-1")
	if deviceID == uuid.Nil || token == "" {
		t.Fatal("device registration returned empty values")
	}
	if start != 1 || end != 10 {
		t.Fatalf("range = %d..%d, want 1..10", start, end)
	}

	// The second device must not overlap.
	_, _, secondStart, secondEnd := h.registerDevice(t, cookie, "mostrador-2")
	if secondStart != 11 || secondEnd != 20 {
		t.Fatalf("second range = %d..%d, want 11..20", secondStart, secondEnd)
	}
}

func TestSyncBatchAcceptsAndDeduplicates(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)
	_, token, _, _ := h.registerDevice(t, cookie, "mostrador-1")

	body := `{"items":[{"action":"invoice","invoice":{"folio":1,"idempotency_key":"k1","issued_at":"2026-10-29T10:00:00Z","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":2}]}}]}`

	first := h.post("/v1/sync/batch", body, nil, token)
	if first.Code != http.StatusOK {
		t.Fatalf("batch = %d: %s", first.Code, first.Body.String())
	}
	var result struct {
		Results []syncsvc.Result `json:"results"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 || result.Results[0].Status != "accepted" {
		t.Fatalf("results = %+v", result.Results)
	}

	replay := h.post("/v1/sync/batch", body, nil, token)
	if err := json.Unmarshal(replay.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Results[0].Status != "duplicate" {
		t.Fatalf("replay status = %q, want duplicate", result.Results[0].Status)
	}

	var quantity int
	if err := h.pool.QueryRow(context.Background(), `
		SELECT quantity FROM products WHERE tenant_id = $1 AND sku = 'AAA-1'`,
		uuid.MustParse(tenantID)).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if quantity != 3 {
		t.Fatalf("quantity = %d, want 3", quantity)
	}
}

func TestSyncBatchRejectsAFolioOutsideTheRange(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)
	_, token, _, _ := h.registerDevice(t, cookie, "mostrador-1")

	body := `{"items":[{"action":"invoice","invoice":{"folio":9999,"idempotency_key":"k1","issued_at":"2026-10-29T10:00:00Z","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":1}]}}]}`
	rec := h.post("/v1/sync/batch", body, nil, token)

	var result struct {
		Results []syncsvc.Result `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Results[0].Status != "folio_conflict" {
		t.Fatalf("status = %q, want folio_conflict", result.Results[0].Status)
	}
}

func TestTwoOfflineDevicesCanOversell(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 1)

	_, tokenA, _, _ := h.registerDevice(t, cookie, "mostrador-a")
	_, tokenB, _, _ := h.registerDevice(t, cookie, "mostrador-b")

	invoice := func(folio int, key string) string {
		return `{"items":[{"action":"invoice","invoice":{"folio":` + itoa(folio) +
			`,"idempotency_key":"` + key + `","issued_at":"2026-10-29T10:00:00Z","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":1}]}}]}`
	}

	if rec := h.post("/v1/sync/batch", invoice(1, "a-1"), nil, tokenA); rec.Code != http.StatusOK {
		t.Fatalf("device A = %d", rec.Code)
	}
	if rec := h.post("/v1/sync/batch", invoice(11, "b-1"), nil, tokenB); rec.Code != http.StatusOK {
		t.Fatalf("device B = %d", rec.Code)
	}

	var quantity int
	var oversold int
	if err := h.pool.QueryRow(context.Background(), `
		SELECT p.quantity,
		       (SELECT count(*) FROM invoices i WHERE i.tenant_id = p.tenant_id AND i.oversold)
		  FROM products p WHERE p.tenant_id = $1 AND p.sku = 'AAA-1'`,
		uuid.MustParse(tenantID)).Scan(&quantity, &oversold); err != nil {
		t.Fatal(err)
	}
	if quantity != -1 {
		t.Fatalf("quantity = %d, want -1", quantity)
	}
	if oversold != 1 {
		t.Fatalf("oversold invoices = %d, want 1", oversold)
	}
}

func TestSyncCatalogAndHeartbeat(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)
	deviceID, token, _, _ := h.registerDevice(t, cookie, "mostrador-1")

	rec := h.getWithBearer("/v1/sync/catalog", token)
	if rec.Code != http.StatusOK {
		t.Fatalf("catalog = %d", rec.Code)
	}
	var delta struct {
		Version  int64 `json:"version"`
		Products []struct {
			SKU string `json:"sku"`
		} `json:"products"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &delta); err != nil {
		t.Fatal(err)
	}
	if delta.Version == 0 || len(delta.Products) != 1 {
		t.Fatalf("delta = %+v", delta)
	}

	heartbeat := h.post("/v1/sync/heartbeat", `{}`, nil, token)
	if heartbeat.Code != http.StatusOK {
		t.Fatalf("heartbeat = %d", heartbeat.Code)
	}

	var lastSeen *string
	if err := h.pool.QueryRow(context.Background(), `
		SELECT last_seen_at::text FROM devices WHERE tenant_id = $1 AND id = $2`,
		uuid.MustParse(tenantID), deviceID).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if lastSeen == nil {
		t.Fatal("heartbeat did not update last_seen_at")
	}
}

func TestSyncCatalogSnapshotETag(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)
	_, token, _, _ := h.registerDevice(t, cookie, "mostrador-1")

	first := h.getWithBearer("/v1/sync/catalog-snapshot", token)
	if first.Code != http.StatusOK {
		t.Fatalf("snapshot = %d: %s", first.Code, first.Body.String())
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("snapshot has no ETag")
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/sync/catalog-snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional snapshot = %d, want 304", rec.Code)
	}

	// The old route stays as a documented deprecated alias.
	if got := h.getWithBearer("/v1/sync/catalog", token); got.Code != http.StatusOK {
		t.Fatalf("legacy catalog = %d", got.Code)
	}
}

func TestSyncBatchRecordsClockSkew(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 5)
	_, token, _, _ := h.registerDevice(t, cookie, "mostrador-1")

	body := `{"items":[{"action":"invoice","invoice":{"folio":1,"idempotency_key":"skew-1","issued_at":"2020-01-01T00:00:00Z","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":1}]}}]}`
	rec := h.post("/v1/sync/batch", body, nil, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch = %d: %s", rec.Code, rec.Body.String())
	}
	var skew int
	if err := h.pool.QueryRow(context.Background(), `
		SELECT clock_skew_seconds FROM invoices
		 WHERE tenant_id = $1 AND idempotency_key = 'skew-1'`,
		uuid.MustParse(tenantID)).Scan(&skew); err != nil {
		t.Fatal(err)
	}
	if skew == 0 {
		t.Fatal("clock skew was not recorded")
	}
}

func TestSyncBatchRejectsUnknownAction(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	_, token, _, _ := h.registerDevice(t, cookie, "mostrador-1")

	rec := h.post("/v1/sync/batch", `{"items":[{"action":"teleport"}]}`, nil, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch = %d", rec.Code)
	}
	var result struct {
		Results []syncsvc.Result `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 || result.Results[0].Status != "rejected" {
		t.Fatalf("results = %+v", result.Results)
	}
}

func TestTwoDevicesNeverCollideOnFolios(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter pass", auth.RoleCashier)
	cookie := cookieFrom(t, h.login(t, "cashier@example.com", "counter pass"))
	h.seedProduct(t, "AAA-1", "Uno", "ps4", 1000, 100)

	_, tokenA, _, _ := h.registerDevice(t, cookie, "mostrador-a")
	_, tokenB, _, _ := h.registerDevice(t, cookie, "mostrador-b")

	for i := 0; i < 5; i++ {
		bodyA := `{"items":[{"action":"invoice","invoice":{"folio":` + itoa(i+1) + `,"idempotency_key":"a-` + itoa(i) + `","issued_at":"2026-10-29T10:00:00Z","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":1}]}}]}`
		bodyB := `{"items":[{"action":"invoice","invoice":{"folio":` + itoa(i+11) + `,"idempotency_key":"b-` + itoa(i) + `","issued_at":"2026-10-29T10:00:00Z","items":[{"sku":"AAA-1","name":"Uno","unit_price_minor":1000,"qty":1}]}}]}`
		if rec := h.post("/v1/sync/batch", bodyA, nil, tokenA); rec.Code != http.StatusOK {
			t.Fatalf("A batch %d = %d", i, rec.Code)
		}
		if rec := h.post("/v1/sync/batch", bodyB, nil, tokenB); rec.Code != http.StatusOK {
			t.Fatalf("B batch %d = %d", i, rec.Code)
		}
	}

	var total, distinct int
	if err := h.pool.QueryRow(context.Background(), `
		SELECT count(*), count(DISTINCT folio) FROM invoices WHERE tenant_id = $1`,
		uuid.MustParse(tenantID)).Scan(&total, &distinct); err != nil {
		t.Fatal(err)
	}
	if total != 10 || distinct != 10 {
		t.Fatalf("invoices/folios = %d/%d, want 10/10", total, distinct)
	}
}

func TestSyncRequiresADeviceToken(t *testing.T) {
	h := newHarness(t)
	rec := h.getWithBearer("/v1/sync/catalog", "not-a-token")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
