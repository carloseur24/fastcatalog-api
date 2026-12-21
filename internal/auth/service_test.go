package auth_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	authpostgres "github.com/carloseur24/fastcatalog-api/internal/auth/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

const serviceTenantID = "00000000-0000-0000-0000-000000000001"

func testService(t *testing.T) (*auth.Service, *pgxpool.Pool) {
	t.Helper()
	dsn := testdb.DSN(t)

	ctx := context.Background()
	if err := db.MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	tenant := uuid.MustParse(serviceTenantID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatalf("seed state: %v", err)
	}

	return auth.NewServiceWithOptions(authpostgres.NewStore(pool), auth.FastArgonParams, time.Hour), pool
}

func TestLoginAndAuthenticate(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	if _, err := service.CreateUser(ctx, tenant, "owner@example.com", "Owner", "correct horse", auth.RoleOwner); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	token, principal, err := service.Login(ctx, "fenixsoft", "OWNER@example.com", "correct horse")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if token == "" {
		t.Fatal("Login returned an empty token")
	}
	if principal.TenantID != tenant || principal.Role != auth.RoleOwner {
		t.Fatalf("principal = %+v", principal)
	}

	resolved, err := service.Authenticate(ctx, token)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if resolved.UserID != principal.UserID || resolved.TenantID != tenant {
		t.Fatalf("resolved = %+v", resolved)
	}
}

func TestLoginRejectsWrongPasswordAndUnknownUser(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)
	if _, err := service.CreateUser(ctx, tenant, "owner@example.com", "Owner", "correct horse", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}

	if _, _, err := service.Login(ctx, "fenixsoft", "owner@example.com", "wrong"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("wrong password error = %v, want auth.ErrInvalidCredentials", err)
	}
	if _, _, err := service.Login(ctx, "fenixsoft", "nobody@example.com", "whatever"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("unknown user error = %v, want auth.ErrInvalidCredentials", err)
	}
	if _, _, err := service.Login(ctx, "other-tenant", "owner@example.com", "correct horse"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Errorf("unknown tenant error = %v, want auth.ErrInvalidCredentials", err)
	}
}

func TestLogoutInvalidatesSession(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)
	if _, err := service.CreateUser(ctx, tenant, "owner@example.com", "Owner", "correct horse", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}

	token, _, err := service.Login(ctx, "fenixsoft", "owner@example.com", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Logout(ctx, token, tenant); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("Authenticate after logout = %v, want auth.ErrUnauthorized", err)
	}
}

func TestExpiredSessionIsRejected(t *testing.T) {
	service, pool := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)
	if _, err := service.CreateUser(ctx, tenant, "owner@example.com", "Owner", "correct horse", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}

	token, _, err := service.Login(ctx, "fenixsoft", "owner@example.com", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE sessions SET expires_at = now() - interval '1 minute'
		 WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expired session = %v, want auth.ErrUnauthorized", err)
	}
}

func TestDeviceTokenLifecycle(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)
	if _, err := service.CreateUser(ctx, tenant, "cashier@example.com", "Cashier", "counter pass", auth.RoleCashier); err != nil {
		t.Fatal(err)
	}

	_, principal, err := service.Login(ctx, "fenixsoft", "cashier@example.com", "counter pass")
	if err != nil {
		t.Fatal(err)
	}

	deviceID, deviceToken, err := service.RegisterDevice(ctx, principal, "mostrador-1")
	if err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	if deviceID == uuid.Nil || deviceToken == "" {
		t.Fatal("RegisterDevice returned empty values")
	}

	resolved, err := service.AuthenticateDevice(ctx, deviceToken)
	if err != nil {
		t.Fatalf("AuthenticateDevice: %v", err)
	}
	if resolved.DeviceID == nil || *resolved.DeviceID != deviceID || resolved.TenantID != tenant {
		t.Fatalf("resolved device = %+v", resolved)
	}

	if err := service.RevokeDevice(ctx, tenant, deviceID); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	if _, err := service.AuthenticateDevice(ctx, deviceToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("revoked device = %v, want auth.ErrUnauthorized", err)
	}
}

func TestSuspendedTenantInvalidatesSessionsAndDevices(t *testing.T) {
	service, pool := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)
	if _, err := service.CreateUser(ctx, tenant, "owner@example.com", "Owner", "correct horse", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}
	token, principal, err := service.Login(ctx, "fenixsoft", "owner@example.com", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	_, deviceToken, err := service.RegisterDevice(ctx, principal, "mostrador")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `UPDATE tenants SET status = 'suspended' WHERE id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(ctx, token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("suspended tenant session = %v, want ErrUnauthorized", err)
	}
	if _, err := service.AuthenticateDevice(ctx, deviceToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("suspended tenant device = %v, want ErrUnauthorized", err)
	}
}

func TestSessionsAreTenantScoped(t *testing.T) {
	service, pool := testService(t)
	ctx := context.Background()
	tenantA := uuid.MustParse(serviceTenantID)

	tenantB := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'otra', 'Otra')`, tenantB); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenantB); err != nil {
		t.Fatal(err)
	}

	if _, err := service.CreateUser(ctx, tenantA, "a@example.com", "A", "password a", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateUser(ctx, tenantB, "b@example.com", "B", "password b", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}

	tokenA, _, err := service.Login(ctx, "fenixsoft", "a@example.com", "password a")
	if err != nil {
		t.Fatal(err)
	}
	tokenB, _, err := service.Login(ctx, "otra", "b@example.com", "password b")
	if err != nil {
		t.Fatal(err)
	}

	resolvedA, err := service.Authenticate(ctx, tokenA)
	if err != nil {
		t.Fatal(err)
	}
	resolvedB, err := service.Authenticate(ctx, tokenB)
	if err != nil {
		t.Fatal(err)
	}
	if resolvedA.TenantID != tenantA {
		t.Errorf("A tenant = %s, want %s", resolvedA.TenantID, tenantA)
	}
	if resolvedB.TenantID != tenantB {
		t.Errorf("B tenant = %s, want %s", resolvedB.TenantID, tenantB)
	}
}

func TestAPITokenLifecycle(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	token, record, err := service.CreateAPIToken(ctx, tenant, " storefront ", []string{auth.ScopeShortLinksWrite}, nil)
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	if !strings.HasPrefix(token, auth.AppTokenPrefix) {
		t.Fatalf("token = %q, want the %q prefix", token, auth.AppTokenPrefix)
	}
	if record.Name != "storefront" || record.TenantID != tenant {
		t.Fatalf("record = %+v", record)
	}
	if bytes.Equal(record.TokenHash, []byte(token)) {
		t.Fatal("the plaintext token was stored instead of its hash")
	}
	if !bytes.Equal(record.TokenHash, auth.HashToken(token)) {
		t.Fatal("stored hash does not match the token")
	}

	listed, err := service.ListAPITokens(ctx, tenant)
	if err != nil {
		t.Fatalf("ListAPITokens: %v", err)
	}
	if len(listed) != 1 || listed[0].Name != "storefront" {
		t.Fatalf("listed = %+v", listed)
	}
	if len(listed[0].TokenHash) != 0 {
		t.Fatal("ListAPITokens leaked the token hash")
	}

	resolved, err := service.AuthenticateAPIToken(ctx, token)
	if err != nil {
		t.Fatalf("AuthenticateAPIToken: %v", err)
	}
	if resolved.TenantID != tenant || !resolved.HasScope(auth.ScopeShortLinksWrite) {
		t.Fatalf("resolved = %+v", resolved)
	}
	if resolved.HasScope(auth.ScopeJobsRun) {
		t.Fatal("token unexpectedly holds a scope it was not granted")
	}

	revoked, err := service.RevokeAPIToken(ctx, tenant, "STOREFRONT")
	if err != nil || !revoked {
		t.Fatalf("RevokeAPIToken = %v, %v", revoked, err)
	}
	if _, err := service.AuthenticateAPIToken(ctx, token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("revoked token = %v, want auth.ErrUnauthorized", err)
	}
	if revoked, err := service.RevokeAPIToken(ctx, tenant, "storefront"); err != nil || revoked {
		t.Fatalf("second RevokeAPIToken = %v, %v; want false, nil", revoked, err)
	}
}

func TestAPITokenRotation(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	original, _, err := service.CreateAPIToken(ctx, tenant, "storefront", []string{auth.ScopeShortLinksWrite}, nil)
	if err != nil {
		t.Fatal(err)
	}

	rotated, record, err := service.RotateAPIToken(ctx, tenant, "storefront", []string{auth.ScopeShortLinksWrite, auth.ScopeJobsRun}, nil)
	if err != nil {
		t.Fatalf("RotateAPIToken: %v", err)
	}
	if rotated == original {
		t.Fatal("rotation returned the old secret")
	}
	if len(record.Scopes) != 2 {
		t.Fatalf("rotated scopes = %v", record.Scopes)
	}
	if _, err := service.AuthenticateAPIToken(ctx, original); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("old token after rotation = %v, want auth.ErrUnauthorized", err)
	}
	resolved, err := service.AuthenticateAPIToken(ctx, rotated)
	if err != nil {
		t.Fatalf("rotated token: %v", err)
	}
	if !resolved.HasScope(auth.ScopeJobsRun) {
		t.Fatalf("rotated scopes = %v, want jobs:run", resolved.Scopes)
	}

	listed, err := service.ListAPITokens(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("rotation created a second row: %+v", listed)
	}
}

func TestAPITokenGrantAddsScopesWithoutRotatingSecret(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	token, _, err := service.CreateAPIToken(ctx, tenant, "storefront", []string{auth.ScopeProductsWrite}, nil)
	if err != nil {
		t.Fatal(err)
	}

	record, changed, err := service.GrantAPITokenScopes(ctx, tenant, "STOREFRONT", []string{auth.ScopeShortLinksWrite})
	if err != nil {
		t.Fatalf("GrantAPITokenScopes: %v", err)
	}
	if !changed {
		t.Fatal("GrantAPITokenScopes reported no change")
	}
	if len(record.Scopes) != 2 || !record.HasScope(auth.ScopeProductsWrite) || !record.HasScope(auth.ScopeShortLinksWrite) {
		t.Fatalf("scopes = %v, want products:write and short-links:write", record.Scopes)
	}

	resolved, err := service.AuthenticateAPIToken(ctx, token)
	if err != nil {
		t.Fatalf("the existing secret stopped working: %v", err)
	}
	if !resolved.HasScope(auth.ScopeShortLinksWrite) {
		t.Fatalf("resolved scopes = %v, want short-links:write", resolved.Scopes)
	}

	again, changed, err := service.GrantAPITokenScopes(ctx, tenant, "storefront", []string{auth.ScopeShortLinksWrite})
	if err != nil {
		t.Fatalf("second GrantAPITokenScopes: %v", err)
	}
	if changed {
		t.Fatal("idempotent grant reported a change")
	}
	if len(again.Scopes) != 2 {
		t.Fatalf("idempotent grant scopes = %v", again.Scopes)
	}
}

func TestAPITokenGrantRejectsMissingOrInvalidInput(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	if _, _, err := service.GrantAPITokenScopes(ctx, tenant, "missing", []string{auth.ScopeShortLinksWrite}); err == nil {
		t.Fatal("GrantAPITokenScopes accepted an unknown name")
	}
	if _, _, err := service.GrantAPITokenScopes(ctx, tenant, "storefront", []string{"everything:write"}); err == nil {
		t.Fatal("GrantAPITokenScopes accepted an unknown scope")
	}
}

func TestAPITokenRotationRejectsUnknownName(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	if _, _, err := service.RotateAPIToken(ctx, tenant, "missing", []string{auth.ScopeShortLinksWrite}, nil); err == nil {
		t.Fatal("RotateAPIToken accepted an unknown name")
	}
}

func TestAPITokenRejectsInvalidInput(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)
	past := time.Now().Add(-time.Minute)

	cases := []struct {
		name      string
		tenantID  uuid.UUID
		tokenName string
		scopes    []string
		expiresAt *time.Time
	}{
		{"missing tenant", uuid.Nil, "app", []string{auth.ScopeShortLinksWrite}, nil},
		{"empty name", tenant, " ", []string{auth.ScopeShortLinksWrite}, nil},
		{"no scopes", tenant, "app", nil, nil},
		{"unknown scope", tenant, "app", []string{"everything:write"}, nil},
		{"past expiry", tenant, "app", []string{auth.ScopeShortLinksWrite}, &past},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := service.CreateAPIToken(ctx, tc.tenantID, tc.tokenName, tc.scopes, tc.expiresAt); err == nil {
				t.Fatal("CreateAPIToken accepted invalid input")
			}
		})
	}
}

func TestAPITokenDeduplicatesScopes(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	_, record, err := service.CreateAPIToken(ctx, tenant, "app", []string{
		auth.ScopeShortLinksWrite,
		auth.ScopeShortLinksWrite,
		auth.ScopeJobsRun,
	}, nil)
	if err != nil {
		t.Fatalf("CreateAPIToken: %v", err)
	}
	if len(record.Scopes) != 2 {
		t.Fatalf("scopes = %v, want two unique entries", record.Scopes)
	}
}

func TestExpiredAPITokenIsRejected(t *testing.T) {
	service, pool := testService(t)
	ctx := context.Background()
	tenant := uuid.MustParse(serviceTenantID)

	expiry := time.Now().Add(time.Hour)
	token, _, err := service.CreateAPIToken(ctx, tenant, "app", []string{auth.ScopeShortLinksWrite}, &expiry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE api_tokens SET expires_at = now() - interval '1 minute'
		 WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AuthenticateAPIToken(ctx, token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expired token = %v, want auth.ErrUnauthorized", err)
	}
}

func TestAPITokensAreTenantScoped(t *testing.T) {
	service, pool := testService(t)
	ctx := context.Background()
	tenantA := uuid.MustParse(serviceTenantID)
	tenantB := uuid.New()
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'otra', 'Otra')`, tenantB); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenantB); err != nil {
		t.Fatal(err)
	}

	token, _, err := service.CreateAPIToken(ctx, tenantA, "storefront", []string{auth.ScopeShortLinksWrite}, nil)
	if err != nil {
		t.Fatal(err)
	}

	listed, err := service.ListAPITokens(ctx, tenantB)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 0 {
		t.Fatalf("tenant B sees tenant A tokens: %+v", listed)
	}
	if revoked, err := service.RevokeAPIToken(ctx, tenantB, "storefront"); err != nil || revoked {
		t.Fatalf("tenant B revoked tenant A token: %v, %v", revoked, err)
	}
	if _, err := service.AuthenticateAPIToken(ctx, token); err != nil {
		t.Fatalf("tenant A token stopped working: %v", err)
	}
}
