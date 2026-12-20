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
	"github.com/carloseur24/fastcatalog-api/internal/shortener"
	shortenerpostgres "github.com/carloseur24/fastcatalog-api/internal/shortener/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

const tenantID = "00000000-0000-0000-0000-000000000001"

type harness struct {
	handler  http.Handler
	pool     *pgxpool.Pool
	database *db.DB
	cache    *catalog.Cache
}

func newHarness(t *testing.T) *harness {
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
	pool := database.Pool

	if _, err := pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	tenant := uuid.MustParse(tenantID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO folio_ranges (id, tenant_id, device_id, start_folio, end_folio, next_folio, status)
		VALUES ($1, $2, NULL, 1, 9999, 1, 'active')`, uuid.New(), tenant); err != nil {
		t.Fatalf("seed folio pool: %v", err)
	}

	service := auth.NewServiceWithOptions(authpostgres.NewStore(pool), auth.FastArgonParams, time.Hour)
	cache := catalog.NewCache(pool, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Minute)
	stockRepo := stockpostgres.NewRepository()
	stockSvc := stock.NewService(stockRepo)
	billingSvc := billing.NewService(billingpostgres.NewRepository(pool, stockRepo))
	shortGen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}
	shortenerSvc := shortener.NewService(shortenerpostgres.NewRepository(pool, shortGen), "")
	handler := New(Deps{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:         pool,
		Pool:       pool,
		Auth:       service,
		Catalog:    cache,
		Products:   product.NewService(productpostgres.NewRepository(pool, stockRepo), cache),
		Billing:    billingSvc,
		Stock:      stockSvc,
		Shortener:  shortenerSvc,
		TenantID:   tenant,
		TenantSlug: "fenixsoft",
		Limiter:    NewLimiter(5, time.Minute),
	})
	return &harness{handler: handler, pool: pool, database: database, cache: cache}
}

func (h *harness) createUser(t *testing.T, email, password string, role auth.Role) uuid.UUID {
	t.Helper()
	tenant := uuid.MustParse(tenantID)
	id, err := auth.NewServiceWithOptions(authpostgres.NewStore(h.pool), auth.FastArgonParams, time.Hour).
		CreateUser(context.Background(), tenant, email, "Test User", password, role)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return id
}

func (h *harness) createAPIToken(t *testing.T, name string, scopes []string, expiresAt *time.Time) string {
	t.Helper()
	token, _, err := auth.NewServiceWithOptions(authpostgres.NewStore(h.pool), auth.FastArgonParams, time.Hour).
		CreateAPIToken(context.Background(), uuid.MustParse(tenantID), name, scopes, expiresAt)
	if err != nil {
		t.Fatalf("create api token: %v", err)
	}
	return token
}

func (h *harness) revokeAPIToken(t *testing.T, name string) bool {
	t.Helper()
	revoked, err := auth.NewServiceWithOptions(authpostgres.NewStore(h.pool), auth.FastArgonParams, time.Hour).
		RevokeAPIToken(context.Background(), uuid.MustParse(tenantID), name)
	if err != nil {
		t.Fatalf("revoke api token: %v", err)
	}
	return revoked
}

func (h *harness) login(t *testing.T, email, password string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/login", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func cookieFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	response := &http.Response{Header: rec.Header()}
	for _, cookie := range response.Cookies() {
		if cookie.Name == sessionCookie {
			return cookie
		}
	}
	t.Fatal("response has no session cookie")
	return nil
}

func TestLoginMeLogoutFlow(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)

	login := h.login(t, "owner@example.com", "correct horse battery")
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200", login.Code)
	}
	cookie := cookieFrom(t, login)
	if !cookie.HttpOnly {
		t.Error("session cookie is not HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", cookie.SameSite)
	}

	me := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/auth/me", nil)
	me.AddCookie(cookie)
	meRec := httptest.NewRecorder()
	h.handler.ServeHTTP(meRec, me)
	if meRec.Code != http.StatusOK {
		t.Fatalf("me status = %d, want 200", meRec.Code)
	}

	var principal auth.Principal
	if err := json.Unmarshal(meRec.Body.Bytes(), &principal); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if principal.Email != "owner@example.com" || principal.Role != auth.RoleOwner {
		t.Errorf("principal = %+v", principal)
	}

	logout := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/logout", nil)
	logout.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	h.handler.ServeHTTP(logoutRec, logout)
	if logoutRec.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want 204", logoutRec.Code)
	}

	after := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/auth/me", nil)
	after.AddCookie(cookie)
	afterRec := httptest.NewRecorder()
	h.handler.ServeHTTP(afterRec, after)
	if afterRec.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout = %d, want 401", afterRec.Code)
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)

	response := h.login(t, "owner@example.com", "wrong password")
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
}

func TestRoleIsEnforced(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "counter password", auth.RoleCashier)
	h.createUser(t, "admin@example.com", "admin password", auth.RoleAdmin)

	cashier := cookieFrom(t, h.login(t, "cashier@example.com", "counter password"))
	admin := cookieFrom(t, h.login(t, "admin@example.com", "admin password"))

	cashierReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/admin/ping", nil)
	cashierReq.AddCookie(cashier)
	cashierRec := httptest.NewRecorder()
	h.handler.ServeHTTP(cashierRec, cashierReq)
	if cashierRec.Code != http.StatusForbidden {
		t.Fatalf("cashier status = %d, want 403", cashierRec.Code)
	}

	adminReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/admin/ping", nil)
	adminReq.AddCookie(admin)
	adminRec := httptest.NewRecorder()
	h.handler.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin status = %d, want 200", adminRec.Code)
	}
}

func TestTenantComesFromSessionNotFromHeader(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	cookie := cookieFrom(t, h.login(t, "owner@example.com", "correct horse battery"))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/auth/me", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-Tenant", "someone-else")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var principal auth.Principal
	if err := json.Unmarshal(rec.Body.Bytes(), &principal); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if principal.TenantID != uuid.MustParse(tenantID) {
		t.Errorf("tenant = %s, want the session tenant", principal.TenantID)
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "owner@example.com", "correct horse battery", auth.RoleOwner)
	h.handler = New(Deps{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:         h.pool,
		Auth:       auth.NewServiceWithOptions(authpostgres.NewStore(h.pool), auth.FastArgonParams, time.Hour),
		TenantSlug: "fenixsoft",
		Limiter:    NewLimiter(2, time.Minute),
	})

	if got := h.login(t, "owner@example.com", "wrong").Code; got != http.StatusUnauthorized {
		t.Fatalf("first attempt = %d, want 401", got)
	}
	if got := h.login(t, "owner@example.com", "wrong").Code; got != http.StatusUnauthorized {
		t.Fatalf("second attempt = %d, want 401", got)
	}
	if got := h.login(t, "owner@example.com", "wrong").Code; got != http.StatusTooManyRequests {
		t.Fatalf("third attempt = %d, want 429", got)
	}
}
