package postgres_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/shortener"
	shortenerpostgres "github.com/carloseur24/fastcatalog-api/internal/shortener/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/testdb"
)

func setup(t *testing.T) (*pgxpool.Pool, uuid.UUID, uuid.UUID) {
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

	seed := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, 'fenixsoft', 'Fenixsoft')`, seed); err != nil {
		t.Fatalf("seed default tenant: %v", err)
	}

	tenant1 := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Test Tenant 1')`,
		tenant1, "tenant1-"+tenant1.String()[:8]); err != nil {
		t.Fatalf("seed tenant 1: %v", err)
	}

	tenant2 := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		INSERT INTO tenants (id, slug, name) VALUES ($1, $2, 'Test Tenant 2')`,
		tenant2, "tenant2-"+tenant2.String()[:8]); err != nil {
		t.Fatalf("seed tenant 2: %v", err)
	}

	return database.Pool, tenant1, tenant2
}

func TestPostgresRepositoryGetOrCreateAndDuplicate(t *testing.T) {
	pool, tenant1, tenant2 := setup(t)
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := shortenerpostgres.NewRepository(pool, gen)
	ctx := context.Background()

	targetURL := "https://fenixsoft.com/product/arroz-mary"

	// 1. Initial creation
	link1, err := repo.GetOrCreate(ctx, tenant1, targetURL)
	if err != nil {
		t.Fatalf("GetOrCreate link1: %v", err)
	}
	if link1.ID == 0 || link1.Slug == "" {
		t.Fatalf("expected non-zero ID and non-empty slug, got ID=%d slug=%q", link1.ID, link1.Slug)
	}
	if link1.OriginalURL != targetURL {
		t.Errorf("original URL = %q, want %q", link1.OriginalURL, targetURL)
	}

	// 2. Duplicate reuse for same tenant
	link1Dup, err := repo.GetOrCreate(ctx, tenant1, targetURL)
	if err != nil {
		t.Fatalf("GetOrCreate link1Dup: %v", err)
	}
	if link1Dup.ID != link1.ID {
		t.Errorf("expected duplicate ID %d, got %d", link1.ID, link1Dup.ID)
	}
	if link1Dup.Slug != link1.Slug {
		t.Errorf("expected duplicate slug %q, got %q", link1.Slug, link1Dup.Slug)
	}

	// 3. Same URL for different tenant -> distinct short link
	link2, err := repo.GetOrCreate(ctx, tenant2, targetURL)
	if err != nil {
		t.Fatalf("GetOrCreate link2: %v", err)
	}
	if link2.ID == link1.ID {
		t.Errorf("expected different ID for tenant2, got %d", link2.ID)
	}
	if link2.Slug == link1.Slug {
		t.Errorf("expected different slug for tenant2, got %q", link2.Slug)
	}
}

func TestPostgresRepositoryGetBySlugAndClicks(t *testing.T) {
	pool, tenant1, _ := setup(t)
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := shortenerpostgres.NewRepository(pool, gen)
	ctx := context.Background()

	targetURL := "https://fenixsoft.com/catalog/ofertas"
	link, err := repo.GetOrCreate(ctx, tenant1, targetURL)
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}

	// Retrieve by slug
	fetched, err := repo.GetBySlug(ctx, link.Slug)
	if err != nil {
		t.Fatalf("GetBySlug: %v", err)
	}
	if fetched.ID != link.ID || fetched.OriginalURL != targetURL {
		t.Errorf("fetched = %+v, want link = %+v", fetched, link)
	}
	if fetched.Clicks != 0 {
		t.Errorf("initial clicks = %d, want 0", fetched.Clicks)
	}

	// Increment clicks
	if err := repo.RecordClick(ctx, link.ID); err != nil {
		t.Fatalf("RecordClick 1: %v", err)
	}
	if err := repo.RecordClick(ctx, link.ID); err != nil {
		t.Fatalf("RecordClick 2: %v", err)
	}

	afterClicks, err := repo.GetBySlug(ctx, link.Slug)
	if err != nil {
		t.Fatalf("GetBySlug after clicks: %v", err)
	}
	if afterClicks.Clicks != 2 {
		t.Errorf("clicks = %d, want 2", afterClicks.Clicks)
	}
}

func TestPostgresRepositoryNotFound(t *testing.T) {
	pool, _, _ := setup(t)
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := shortenerpostgres.NewRepository(pool, gen)
	ctx := context.Background()

	_, err = repo.GetBySlug(ctx, "nonexistent999")
	if !errors.Is(err, shortener.ErrNotFound) {
		t.Errorf("error = %v, want %v", err, shortener.ErrNotFound)
	}
}

func TestPostgresRepositoryConcurrentInserts(t *testing.T) {
	pool, tenant1, _ := setup(t)
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := shortenerpostgres.NewRepository(pool, gen)
	ctx := context.Background()
	targetURL := "https://fenixsoft.com/concurrency-test"

	const concurrency = 10
	var wg sync.WaitGroup
	results := make([]*shortener.ShortLink, concurrency)
	errorsList := make([]error, concurrency)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			l, err := repo.GetOrCreate(ctx, tenant1, targetURL)
			results[idx] = l
			errorsList[idx] = err
		}(i)
	}

	wg.Wait()

	for i := 0; i < concurrency; i++ {
		if errorsList[i] != nil {
			t.Fatalf("concurrent worker %d failed: %v", i, errorsList[i])
		}
	}

	canonicalSlug := results[0].Slug
	canonicalID := results[0].ID
	for i := 1; i < concurrency; i++ {
		if results[i].Slug != canonicalSlug || results[i].ID != canonicalID {
			t.Errorf("worker %d returned different link: id=%d slug=%q, expected id=%d slug=%q",
				i, results[i].ID, results[i].Slug, canonicalID, canonicalSlug)
		}
	}
}
