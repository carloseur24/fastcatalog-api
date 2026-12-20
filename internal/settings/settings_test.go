package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/settings"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

func setup(t *testing.T) (*settings.Service, uuid.UUID) {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx := context.Background()
	if err := db.MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	database, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(database.Close)

	if _, err := database.Pool.Exec(ctx, `TRUNCATE tenants CASCADE`); err != nil {
		t.Fatal(err)
	}
	tenant := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Settings')`,
		tenant, "settings-"+tenant.String()[:8]); err != nil {
		t.Fatal(err)
	}
	return settings.NewService(database.Pool), tenant
}

func TestPatchRejectsUnknownSection(t *testing.T) {
	service, tenant := setup(t)
	_, err := service.Patch(context.Background(), tenant, "arbitrary", json.RawMessage(`{}`), auth.RoleOwner)
	if !errors.Is(err, settings.ErrInvalidSection) {
		t.Fatalf("err = %v, want ErrInvalidSection", err)
	}
}

func TestPatchRejectsNonObjectValue(t *testing.T) {
	service, tenant := setup(t)
	_, err := service.Patch(context.Background(), tenant, "storefront", json.RawMessage(`[]`), auth.RoleOwner)
	if !errors.Is(err, settings.ErrInvalidValue) {
		t.Fatalf("err = %v, want ErrInvalidValue", err)
	}
}

func TestPatchAndGetRespectSensitiveSections(t *testing.T) {
	service, tenant := setup(t)
	ctx := context.Background()

	if _, err := service.Patch(ctx, tenant, "billing", json.RawMessage(`{"currency":"USD"}`), auth.RoleOwner); err != nil {
		t.Fatalf("owner billing patch: %v", err)
	}
	if _, err := service.Patch(ctx, tenant, "storefront", json.RawMessage(`{"title":"Tienda"}`), auth.RoleAdmin); err != nil {
		t.Fatalf("admin storefront patch: %v", err)
	}
	if _, err := service.Patch(ctx, tenant, "security", json.RawMessage(`{}`), auth.RoleAdmin); !errors.Is(err, settings.ErrForbidden) {
		t.Fatalf("admin security patch err = %v, want ErrForbidden", err)
	}

	ownerSections, err := service.Get(ctx, tenant, auth.RoleOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ownerSections["billing"]; !ok {
		t.Error("owner cannot read billing")
	}
	viewerSections, err := service.Get(ctx, tenant, auth.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := viewerSections["billing"]; ok {
		t.Error("viewer can read billing")
	}
	if _, ok := viewerSections["storefront"]; !ok {
		t.Error("viewer cannot read storefront")
	}
}
