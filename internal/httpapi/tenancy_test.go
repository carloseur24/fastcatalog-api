package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	authpostgres "github.com/carloseur24/fastcatalog-api/internal/auth/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	billingpostgres "github.com/carloseur24/fastcatalog-api/internal/billing/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/catalog"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	productpostgres "github.com/carloseur24/fastcatalog-api/internal/product/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

type multiTenant struct {
	pool      *pgxpool.Pool
	database  *db.DB
	cache     *catalog.Cache
	service   *auth.Service
	stock     *stock.Service
	billing   *billing.Service
	stockRepo stock.Repository
}

func newMultiTenant(t *testing.T) *multiTenant {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx := context.Background()
	if err := db.MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	database, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(database.Close)

	if _, err := database.Pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for _, seed := range []struct {
		id   uuid.UUID
		slug string
	}{
		{uuid.MustParse(tenantID), "fenixsoft"},
		{uuid.MustParse(secondTenantID), "otra"},
	} {
		if _, err := database.Pool.Exec(ctx,
			`INSERT INTO tenants (id, slug, name) VALUES ($1, $2, $2)`, seed.id, seed.slug); err != nil {
			t.Fatalf("seed tenant %s: %v", seed.slug, err)
		}
		if _, err := database.Pool.Exec(ctx,
			`INSERT INTO tenant_state (tenant_id) VALUES ($1)`, seed.id); err != nil {
			t.Fatalf("seed state %s: %v", seed.slug, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			INSERT INTO folio_ranges (id, tenant_id, device_id, start_folio, end_folio, next_folio, status)
			VALUES ($1, $2, NULL, 1, 9999, 1, 'active')`, uuid.New(), seed.id); err != nil {
			t.Fatalf("seed folios %s: %v", seed.slug, err)
		}
	}

	service := auth.NewServiceWithOptions(authpostgres.NewStore(database.Pool), auth.FastArgonParams, time.Hour)
	cache := catalog.NewCache(database.Pool, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Minute)
	stockRepo := stockpostgres.NewRepository()
	stockSvc := stock.NewService(stockRepo)
	billingSvc := billing.NewService(billingpostgres.NewRepository(database.Pool, stockRepo))
	return &multiTenant{
		pool: database.Pool, database: database, cache: cache, service: service,
		stock: stockSvc, billing: billingSvc, stockRepo: stockRepo,
	}
}

func (m *multiTenant) harness(slug string, pinned uuid.UUID) *harness {
	handler := New(Deps{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:         m.pool,
		Pool:       m.pool,
		Auth:       m.service,
		Catalog:    m.cache,
		Products:   product.NewService(productpostgres.NewRepository(m.pool, m.stockRepo), m.cache),
		Billing:    m.billing,
		Stock:      m.stock,
		TenantID:   pinned,
		TenantSlug: slug,
		Limiter:    NewLimiter(10, time.Minute),
	})
	return &harness{handler: handler, pool: m.pool, database: m.database, cache: m.cache}
}

func (m *multiTenant) createUser(t *testing.T, tenant uuid.UUID, email, password string) {
	t.Helper()
	if _, err := m.service.CreateUser(context.Background(), tenant, email, "Test User", password, auth.RoleOwner); err != nil {
		t.Fatalf("create user: %v", err)
	}
}

const secondTenantID = "00000000-0000-0000-0000-000000000002"

func TestTwoTenantReadIsolationAndSpoofedHeader(t *testing.T) {
	m := newMultiTenant(t)
	tenantA := uuid.MustParse(tenantID)
	tenantB := uuid.MustParse(secondTenantID)
	m.createUser(t, tenantA, "a@example.com", "password a")
	m.createUser(t, tenantB, "b@example.com", "password b")

	hA := m.harness("fenixsoft", uuid.Nil)
	hB := m.harness("otra", uuid.Nil)
	cookieA := cookieFrom(t, hA.login(t, "a@example.com", "password a"))
	cookieB := cookieFrom(t, hB.login(t, "b@example.com", "password b"))
	hA.seedProduct(t, "AAA-1", "Producto A", "ps4", 1000, 5)

	pageA := requireListEnvelope(t, hA.do(http.MethodGet, "/v1/products", "", cookieA, ""), "tenant A products")
	if len(pageA["items"].([]any)) != 1 {
		t.Fatalf("tenant A items = %v", pageA["items"])
	}

	pageB := requireListEnvelope(t, hB.do(http.MethodGet, "/v1/products", "", cookieB, ""), "tenant B products")
	if len(pageB["items"].([]any)) != 0 {
		t.Fatalf("tenant B saw tenant A products: %v", pageB["items"])
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/products", nil)
	req.AddCookie(cookieA)
	req.Header.Set("X-Tenant", tenantB.String())
	rec := httptest.NewRecorder()
	hA.handler.ServeHTTP(rec, req)
	requireStatus(t, rec, http.StatusOK, "spoofed tenant header")
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body["items"].([]any)) != 1 {
		t.Fatalf("X-Tenant header changed the tenant: %v", body["items"])
	}
}

func TestTwoTenantWriteAndDeviceIsolation(t *testing.T) {
	m := newMultiTenant(t)
	tenantA := uuid.MustParse(tenantID)
	tenantB := uuid.MustParse(secondTenantID)
	m.createUser(t, tenantA, "a@example.com", "password a")
	m.createUser(t, tenantB, "b@example.com", "password b")

	hA := m.harness("fenixsoft", uuid.Nil)
	hB := m.harness("otra", uuid.Nil)
	cookieA := cookieFrom(t, hA.login(t, "a@example.com", "password a"))
	cookieB := cookieFrom(t, hB.login(t, "b@example.com", "password b"))
	hA.seedProduct(t, "AAA-1", "Producto A", "ps4", 1000, 5)
	_ = cookieA

	invoice := hB.do(http.MethodPost, "/v1/invoices",
		`{"folio":1,"idempotency_key":"tenant-b-1","issued_at":"2026-11-07T10:00:00Z",`+
			`"currency":"USD","items":[{"sku":"AAA-1","name":"Producto A","unit_price_minor":1000,"qty":1}]}`,
		cookieB, "")
	requireStatus(t, invoice, http.StatusCreated, "tenant B invoice")

	var invoiceTenant uuid.UUID
	if err := m.pool.QueryRow(context.Background(),
		`SELECT tenant_id FROM invoices WHERE idempotency_key = 'tenant-b-1'`).Scan(&invoiceTenant); err != nil {
		t.Fatal(err)
	}
	if invoiceTenant != tenantB {
		t.Fatalf("invoice tenant = %s, want %s", invoiceTenant, tenantB)
	}
	var quantity int
	if err := m.pool.QueryRow(context.Background(),
		`SELECT quantity FROM products WHERE tenant_id = $1 AND sku = 'AAA-1'`, tenantA).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if quantity != 5 {
		t.Fatalf("tenant A stock changed to %d", quantity)
	}

	deviceID, token, _, _ := hB.registerDevice(t, cookieB, "tenant-b-device")
	heartbeat := hA.do(http.MethodPost, "/v1/sync/heartbeat", `{}`, nil, token)
	requireStatus(t, heartbeat, http.StatusOK, "tenant B device heartbeat")

	var lastSeen *string
	if err := m.pool.QueryRow(context.Background(), `
		SELECT last_seen_at::text FROM devices WHERE tenant_id = $1 AND id = $2`,
		tenantB, deviceID).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if lastSeen == nil {
		t.Fatal("tenant B device was not updated")
	}
	var aDevices int
	if err := m.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM devices WHERE tenant_id = $1`, tenantA).Scan(&aDevices); err != nil {
		t.Fatal(err)
	}
	if aDevices != 0 {
		t.Fatalf("tenant A devices = %d, want 0", aDevices)
	}
}

func TestSingleTenantRejectsForeignPrincipal(t *testing.T) {
	m := newMultiTenant(t)
	tenantA := uuid.MustParse(tenantID)
	tenantB := uuid.MustParse(secondTenantID)
	m.createUser(t, tenantA, "a@example.com", "password a")
	m.createUser(t, tenantB, "b@example.com", "password b")

	hB := m.harness("otra", uuid.Nil)
	cookieB := cookieFrom(t, hB.login(t, "b@example.com", "password b"))
	deviceID, token, _, _ := hB.registerDevice(t, cookieB, "tenant-b-device")

	pinned := m.harness("fenixsoft", tenantA)
	requireProblem(t, pinned.do(http.MethodGet, "/v1/products", "", cookieB, ""),
		http.StatusForbidden, "forbidden", "foreign tenant cookie")
	requireProblem(t, pinned.do(http.MethodPost, "/v1/sync/heartbeat", `{}`, nil, token),
		http.StatusForbidden, "forbidden", "foreign tenant device")

	var lastSeen *string
	if err := m.pool.QueryRow(context.Background(), `
		SELECT last_seen_at::text FROM devices WHERE id = $1`, deviceID).Scan(&lastSeen); err != nil {
		t.Fatal(err)
	}
	if lastSeen != nil {
		t.Fatal("foreign device heartbeat was applied despite the tenant guard")
	}
}

func TestCSRFRejectsCrossOriginUnsafeRequests(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	cookie := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/products", strings.NewReader(`{"sku":"CSRF-1","name":"Nope"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	requireProblem(t, rec, http.StatusForbidden, "csrf", "cross-origin product create")

	// Referer is checked when Origin is absent.
	refererReq := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/v1/settings", strings.NewReader(`{"section":"storefront","value":{}}`))
	refererReq.Header.Set("Content-Type", "application/json")
	refererReq.Header.Set("Referer", "https://evil.example/form")
	refererReq.AddCookie(cookie)
	refererRec := httptest.NewRecorder()
	h.handler.ServeHTTP(refererRec, refererReq)
	requireProblem(t, refererRec, http.StatusForbidden, "csrf", "cross-origin settings patch")

	// Logout is unsafe too.
	logoutReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/logout", nil)
	logoutReq.Header.Set("Origin", "https://evil.example")
	logoutReq.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	h.handler.ServeHTTP(logoutRec, logoutReq)
	requireProblem(t, logoutRec, http.StatusForbidden, "csrf", "cross-origin logout")

	// A matching origin is allowed.
	sameOrigin := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/v1/settings", strings.NewReader(`{"section":"storefront","value":{}}`))
	sameOrigin.Header.Set("Content-Type", "application/json")
	sameOrigin.Header.Set("Origin", "http://example.com")
	sameOrigin.AddCookie(cookie)
	sameOriginRec := httptest.NewRecorder()
	h.handler.ServeHTTP(sameOriginRec, sameOrigin)
	requireStatus(t, sameOriginRec, http.StatusOK, "same-origin settings patch")
}

func TestSensitiveSettingsAndOwnerOnlyJobs(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.createUser(t, "admin@example.com", "admin password", auth.RoleAdmin)
	owner := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))
	admin := cookieFrom(t, h.login(t, "admin@example.com", "admin password"))

	requireProblem(t, h.do(http.MethodPatch, "/v1/settings",
		`{"section":"billing","value":{"currency":"USD"}}`, admin, ""),
		http.StatusForbidden, "forbidden", "admin billing settings")

	requireStatus(t, h.do(http.MethodPatch, "/v1/settings",
		`{"section":"storefront","value":{"title":"ok"}}`, admin, ""),
		http.StatusOK, "admin storefront settings")

	requireProblem(t, h.do(http.MethodPost, "/v1/jobs",
		`{"type":"sheet.import","payload":{}}`, admin, ""),
		http.StatusForbidden, "forbidden", "admin sheet import")

	requireStatus(t, h.do(http.MethodPost, "/v1/jobs",
		`{"type":"stock.reconcile","payload":{}}`, admin, ""),
		http.StatusCreated, "admin stock reconcile")

	requireProblem(t, h.do(http.MethodPost, "/v1/jobs",
		`{"type":"unknown.job","payload":{}}`, owner, ""),
		http.StatusBadRequest, "bad_request", "unknown job type")
}
