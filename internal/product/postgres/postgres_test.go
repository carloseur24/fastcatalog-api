package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	productpostgres "github.com/carloseur24/fastcatalog-api/internal/product/postgres"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

func setup(t *testing.T) (*pgxpool.Pool, uuid.UUID) {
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
		t.Fatalf("truncate: %v", err)
	}
	// Keep the migration-seeded tenant available for packages that expect it.
	seed := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, seed); err != nil {
		t.Fatalf("seed default tenant: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, seed); err != nil {
		t.Fatalf("seed default state: %v", err)
	}
	tenant := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Test Tenant')`,
		tenant, "test-"+tenant.String()[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `INSERT INTO tenant_state (tenant_id) VALUES ($1)`, tenant); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	return database.Pool, tenant
}

func TestCreateGetListAndUpdate(t *testing.T) {
	pool, tenant := setup(t)
	repo := productpostgres.NewRepository(pool, stockpostgres.NewRepository())
	ctx := context.Background()

	created, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "AAA-1", Name: "Producto Uno", Unit: "unidad", Quantity: 4,
		PriceVESMinor: 100, PriceBCVMinor: 90, PriceUSDMinor: 10,
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Quantity != 4 || created.Status != "active" {
		t.Fatalf("created = %+v", created)
	}
	var movements int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM stock_movements
		 WHERE tenant_id = $1 AND product_id = $2`, tenant, created.ID).Scan(&movements); err != nil {
		t.Fatal(err)
	}
	if movements != 1 {
		t.Fatalf("opening movements = %d, want 1", movements)
	}

	got, err := repo.Get(ctx, tenant, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.SKU != "AAA-1" {
		t.Fatalf("got = %+v", got)
	}

	if _, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "BBB-2", Name: "Producto Dos", Unit: "unidad",
	}, uuid.New(), nil); err != nil {
		t.Fatal(err)
	}
	page, err := repo.List(ctx, tenant, product.ListFilter{Limit: 1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 1 || page.NextCursor != "AAA-1" {
		t.Fatalf("page = %+v", page)
	}
	second, err := repo.List(ctx, tenant, product.ListFilter{Cursor: page.NextCursor, Limit: 1, Status: "active"})
	if err != nil || len(second.Items) != 1 || second.Items[0].SKU != "BBB-2" {
		t.Fatalf("second page = %+v err=%v", second, err)
	}
	if _, err := repo.List(ctx, tenant, product.ListFilter{Status: "retired"}); err != nil {
		t.Fatalf("retired list: %v", err)
	}

	name := "Renombrado"
	updated, err := repo.Update(ctx, tenant, created.ID, product.UpdateInput{Name: &name}, nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Name != "Renombrado" {
		t.Fatalf("updated = %+v", updated)
	}

	catalogRows, err := productpostgres.LoadCatalog(ctx, pool, tenant)
	if err != nil || len(catalogRows) != 2 || catalogRows[0].SKU != "AAA-1" {
		t.Fatalf("LoadCatalog = %+v err=%v", catalogRows, err)
	}

	change, err := repo.UpdatePrice(ctx, tenant, created.ID,
		product.Prices{VES: 200, BCV: 180, USD: 20}, "admin", nil)
	if err != nil {
		t.Fatalf("UpdatePrice: %v", err)
	}
	if change.BeforeUSDMinor != 10 || change.AfterUSDMinor != 20 {
		t.Fatalf("change = %+v", change)
	}
	var priceChanges int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM price_changes WHERE tenant_id = $1 AND product_id = $2`,
		tenant, created.ID).Scan(&priceChanges); err != nil {
		t.Fatal(err)
	}
	if priceChanges != 1 {
		t.Fatalf("price changes = %d, want 1", priceChanges)
	}
}

func TestCreateGeneratesUniqueAndNormalizedSlugs(t *testing.T) {
	pool, tenant := setup(t)
	repo := productpostgres.NewRepository(pool, stockpostgres.NewRepository())
	ctx := context.Background()

	first, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "SLUG-1", Name: "Producto Uno", Unit: "unidad",
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("Create first: %v", err)
	}
	if first.Slug != "producto-uno" {
		t.Fatalf("first slug = %q", first.Slug)
	}

	second, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "SLUG-2", Name: "Producto Uno", Unit: "unidad",
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("Create second: %v", err)
	}
	if second.Slug != "producto-uno-2" {
		t.Fatalf("second slug = %q", second.Slug)
	}

	explicit, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "SLUG-3", Name: "PlayStation", Slug: " PS3 Slim ", Unit: "unidad",
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("Create explicit: %v", err)
	}
	if explicit.Slug != "ps3-slim" {
		t.Fatalf("explicit slug = %q", explicit.Slug)
	}

	if _, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "SLUG-4", Name: "Duplicado", Slug: "ps3-slim", Unit: "unidad",
	}, uuid.New(), nil); !errors.Is(err, product.ErrAlreadyExists) {
		t.Fatalf("duplicate slug err = %v, want ErrAlreadyExists", err)
	}
}

func TestUpdateSlugRecordsAliasAndReservesIt(t *testing.T) {
	pool, tenant := setup(t)
	repo := productpostgres.NewRepository(pool, stockpostgres.NewRepository())
	ctx := context.Background()

	created, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "ALIAS-1", Name: "Producto Alias", Unit: "unidad",
	}, uuid.New(), nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	newSlug := "producto-alias-nuevo"
	updated, err := repo.Update(ctx, tenant, created.ID, product.UpdateInput{Slug: &newSlug}, nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Slug != newSlug {
		t.Fatalf("updated slug = %q", updated.Slug)
	}

	var owner uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT product_id FROM product_slug_aliases
		 WHERE tenant_id = $1 AND slug = $2`, tenant, created.Slug).Scan(&owner); err != nil {
		t.Fatalf("read alias: %v", err)
	}
	if owner != created.ID {
		t.Fatalf("alias owner = %s, want %s", owner, created.ID)
	}

	if _, err := repo.Create(ctx, tenant, product.CreateInput{
		SKU: "ALIAS-2", Name: "Otro", Slug: created.Slug, Unit: "unidad",
	}, uuid.New(), nil); !errors.Is(err, product.ErrAlreadyExists) {
		t.Fatalf("alias reuse err = %v, want ErrAlreadyExists", err)
	}
}

func TestImportWriterGeneratesSlugAndPreservesIt(t *testing.T) {
	pool, tenant := setup(t)
	writer := productpostgres.NewImportWriter()
	ctx := context.Background()
	runID := uuid.New()

	err := platformpg.WithTenant(ctx, pool, tenant, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := writer.UpsertImported(ctx, tx, tenant, runID, product.ImportRow{
			SKU: "IMP-SLUG", Name: "Importado Slug", Category: "PS4", Unit: "unidad",
		}); err != nil {
			return err
		}
		_, err := writer.UpsertImported(ctx, tx, tenant, uuid.New(), product.ImportRow{
			SKU: "IMP-SLUG", Name: "Importado Slug Renombrado", Category: "PS4", Unit: "unidad",
		})
		return err
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}

	var slug string
	if err := pool.QueryRow(ctx, `
		SELECT slug FROM products WHERE tenant_id = $1 AND sku = 'IMP-SLUG'`,
		tenant).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if slug != "importado-slug" {
		t.Fatalf("slug = %q, want importado-slug (re-import must not replace it)", slug)
	}
}

func TestMissingProductReturnsDomainError(t *testing.T) {
	pool, tenant := setup(t)
	repo := productpostgres.NewRepository(pool, stockpostgres.NewRepository())
	ctx := context.Background()

	if _, err := repo.Get(ctx, tenant, uuid.New()); !errors.Is(err, product.ErrNotFound) {
		t.Fatalf("Get err = %v, want ErrNotFound", err)
	}
	if _, err := repo.Update(ctx, tenant, uuid.New(), product.UpdateInput{}, nil); !errors.Is(err, product.ErrNotFound) {
		t.Fatalf("Update err = %v, want ErrNotFound", err)
	}
	if _, err := repo.UpdatePrice(ctx, tenant, uuid.New(), product.Prices{}, "admin", nil); !errors.Is(err, product.ErrNotFound) {
		t.Fatalf("UpdatePrice err = %v, want ErrNotFound", err)
	}
}

func TestImportWriterUpsertsAndRetires(t *testing.T) {
	pool, tenant := setup(t)
	writer := productpostgres.NewImportWriter()
	ctx := context.Background()
	runID := uuid.New()

	err := platformpg.WithTenant(ctx, pool, tenant, func(ctx context.Context, tx pgx.Tx) error {
		created, err := writer.UpsertImported(ctx, tx, tenant, runID, product.ImportRow{
			SKU: "IMP-1", Name: "Importado", Category: "PS4",
			ItemType: "juego", Unit: "unidad", Quantity: 5,
			PriceVESMinor: 1000, PriceBCVMinor: 900, PriceUSDMinor: 100,
		})
		if err != nil {
			return err
		}
		if !created {
			t.Error("first upsert did not create")
		}

		created, err = writer.UpsertImported(ctx, tx, tenant, uuid.New(), product.ImportRow{
			SKU: "IMP-1", Name: "Importado v2", Category: "PS4",
			ItemType: "juego", Unit: "unidad", Quantity: 7,
			PriceVESMinor: 2000, PriceBCVMinor: 1800, PriceUSDMinor: 200,
		})
		if err != nil {
			return err
		}
		if created {
			t.Error("second upsert reported created")
		}

		missing, err := writer.RetireMissing(ctx, tx, tenant, []string{"IMP-1"})
		if err != nil {
			return err
		}
		if missing != 0 {
			t.Errorf("retired %d seen products", missing)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("import transaction: %v", err)
	}

	var name string
	var quantity int
	if err := pool.QueryRow(ctx, `
		SELECT name, quantity FROM products WHERE tenant_id = $1 AND sku = 'IMP-1'`,
		tenant).Scan(&name, &quantity); err != nil {
		t.Fatal(err)
	}
	if name != "Importado v2" || quantity != 7 {
		t.Fatalf("name/quantity = %q/%d", name, quantity)
	}

	err = platformpg.WithTenant(ctx, pool, tenant, func(ctx context.Context, tx pgx.Tx) error {
		missing, err := writer.RetireMissing(ctx, tx, tenant, []string{})
		if err != nil {
			return err
		}
		if missing != 1 {
			t.Errorf("retired = %d, want 1", missing)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retire transaction: %v", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `
		SELECT status FROM products WHERE tenant_id = $1 AND sku = 'IMP-1'`,
		tenant).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "missing_from_source" {
		t.Fatalf("status = %q", status)
	}
}
