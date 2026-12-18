package shortener_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/shortener"
)

type inMemoryRepo struct {
	mu        sync.Mutex
	seq       uint64
	gen       *shortener.Generator
	byTenant  map[string]*shortener.ShortLink
	bySlug    map[string]*shortener.ShortLink
	byID      map[uint64]*shortener.ShortLink
	clickChan chan uint64
}

func newInMemoryRepo(gen *shortener.Generator) *inMemoryRepo {
	return &inMemoryRepo{
		gen:       gen,
		byTenant:  make(map[string]*shortener.ShortLink),
		bySlug:    make(map[string]*shortener.ShortLink),
		byID:      make(map[uint64]*shortener.ShortLink),
		clickChan: make(chan uint64, 100),
	}
}

func (m *inMemoryRepo) GetOrCreate(ctx context.Context, tenantID uuid.UUID, originalURL string) (*shortener.ShortLink, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := tenantID.String() + ":" + originalURL
	if existing, found := m.byTenant[key]; found {
		return existing, nil
	}

	m.seq++
	slug, err := m.gen.EncodeID(m.seq)
	if err != nil {
		return nil, err
	}

	link := &shortener.ShortLink{
		ID:          m.seq,
		TenantID:    tenantID,
		Slug:        slug,
		OriginalURL: originalURL,
		Clicks:      0,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	m.byTenant[key] = link
	m.bySlug[slug] = link
	m.byID[m.seq] = link

	return link, nil
}

func (m *inMemoryRepo) GetBySlug(ctx context.Context, slug string) (*shortener.ShortLink, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	link, found := m.bySlug[slug]
	if !found {
		return nil, shortener.ErrNotFound
	}
	return link, nil
}

func (m *inMemoryRepo) RecordClick(ctx context.Context, id uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	link, found := m.byID[id]
	if !found {
		return shortener.ErrNotFound
	}
	link.Clicks++
	select {
	case m.clickChan <- id:
	default:
	}
	return nil
}

func TestServiceShortenBaseURL(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := newInMemoryRepo(gen)
	svc := shortener.NewService(repo, "https://s.fenixsoft.com/")

	tenantID := uuid.New()
	targetURL := "https://fenixsoft.com/product/harina-pan"

	res, err := svc.Shorten(context.Background(), tenantID, shortener.CreateLinkInput{OriginalURL: targetURL}, "api.fenixsoft.com")
	if err != nil {
		t.Fatalf("Shorten: %v", err)
	}

	if res.Slug == "" {
		t.Error("expected non-empty slug")
	}
	if res.OriginalURL != targetURL {
		t.Errorf("original URL = %q, want %q", res.OriginalURL, targetURL)
	}
	expectedPrefix := "https://s.fenixsoft.com/s/"
	if !strings.HasPrefix(res.ShortURL, expectedPrefix) {
		t.Errorf("short URL %q does not have prefix %q", res.ShortURL, expectedPrefix)
	}
}

func TestServiceShortenHostFallback(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := newInMemoryRepo(gen)
	svc := shortener.NewService(repo, "")

	tenantID := uuid.New()
	targetURL := "https://fenixsoft.com/q/harina"

	// Fallback to host header with localhost
	resLocal, err := svc.Shorten(context.Background(), tenantID, shortener.CreateLinkInput{OriginalURL: targetURL}, "localhost:8080")
	if err != nil {
		t.Fatalf("Shorten localhost: %v", err)
	}
	if !strings.HasPrefix(resLocal.ShortURL, "http://localhost:8080/s/") {
		t.Errorf("short URL %q does not match http://localhost:8080/s/", resLocal.ShortURL)
	}

	// Fallback to production host
	targetURL2 := "https://fenixsoft.com/q/arroz"
	resProd, err := svc.Shorten(context.Background(), tenantID, shortener.CreateLinkInput{OriginalURL: targetURL2}, "api.fenixsoft.com")
	if err != nil {
		t.Fatalf("Shorten prod host: %v", err)
	}
	if !strings.HasPrefix(resProd.ShortURL, "https://api.fenixsoft.com/s/") {
		t.Errorf("short URL %q does not match https://api.fenixsoft.com/s/", resProd.ShortURL)
	}

	// No host header fallback
	targetURL3 := "https://fenixsoft.com/q/pasta"
	resRelative, err := svc.Shorten(context.Background(), tenantID, shortener.CreateLinkInput{OriginalURL: targetURL3}, "")
	if err != nil {
		t.Fatalf("Shorten relative: %v", err)
	}
	if !strings.HasPrefix(resRelative.ShortURL, "/s/") {
		t.Errorf("short URL %q does not start with /s/", resRelative.ShortURL)
	}
}

func TestServiceShortenDeduplicationAndIsolation(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := newInMemoryRepo(gen)
	svc := shortener.NewService(repo, "https://s.fenixsoft.com")

	tenant1 := uuid.New()
	tenant2 := uuid.New()
	targetURL := "https://fenixsoft.com/product/arroz-mary"

	res1, err := svc.Shorten(context.Background(), tenant1, shortener.CreateLinkInput{OriginalURL: targetURL}, "")
	if err != nil {
		t.Fatalf("Shorten tenant1: %v", err)
	}

	// Shortening same URL for same tenant returns existing slug
	res1Duplicate, err := svc.Shorten(context.Background(), tenant1, shortener.CreateLinkInput{OriginalURL: targetURL}, "")
	if err != nil {
		t.Fatalf("Shorten duplicate tenant1: %v", err)
	}
	if res1.Slug != res1Duplicate.Slug {
		t.Errorf("expected deduplication slug %q, got %q", res1.Slug, res1Duplicate.Slug)
	}

	// Shortening same URL for different tenant creates new slug
	res2, err := svc.Shorten(context.Background(), tenant2, shortener.CreateLinkInput{OriginalURL: targetURL}, "")
	if err != nil {
		t.Fatalf("Shorten tenant2: %v", err)
	}
	if res1.Slug == res2.Slug {
		t.Errorf("expected distinct slug for tenant2, got same %q", res2.Slug)
	}
}

func TestServiceValidation(t *testing.T) {
	gen, _ := shortener.NewGenerator()
	repo := newInMemoryRepo(gen)
	svc := shortener.NewService(repo, "")
	tenantID := uuid.New()

	cases := []struct {
		name    string
		url     string
		wantErr error
	}{
		{"empty url", "", shortener.ErrInvalidURL},
		{"ftp scheme", "ftp://example.com/file", shortener.ErrInvalidURL},
		{"javascript scheme", "javascript:alert(1)", shortener.ErrInvalidURL},
		{"relative url", "/products/123", shortener.ErrInvalidURL},
		{"url too long", "https://example.com/" + strings.Repeat("a", 2050), shortener.ErrURLTooLong},
		{"recursive short link", "https://example.com/s/abcdef", shortener.ErrRecursiveURL},
		{"recursive short root", "https://example.com/s", shortener.ErrRecursiveURL},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Shorten(context.Background(), tenantID, shortener.CreateLinkInput{OriginalURL: tc.url}, "")
			if err == nil {
				t.Fatalf("expected error for %q, got nil", tc.url)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestServiceResolveAndClickTracking(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	repo := newInMemoryRepo(gen)
	svc := shortener.NewService(repo, "https://s.fenixsoft.com")

	var recordedID atomic.Uint64
	done := make(chan struct{}, 1)
	svc.SetAsyncClickFn(func(id uint64) {
		recordedID.Store(id)
		_ = repo.RecordClick(context.Background(), id)
		select {
		case done <- struct{}{}:
		default:
		}
	})

	tenantID := uuid.New()
	targetURL := "https://fenixsoft.com/catalog/ofertas"
	res, err := svc.Shorten(context.Background(), tenantID, shortener.CreateLinkInput{OriginalURL: targetURL}, "")
	if err != nil {
		t.Fatalf("Shorten: %v", err)
	}

	link, err := svc.Resolve(context.Background(), res.Slug)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if link.OriginalURL != targetURL {
		t.Errorf("resolved url = %q, want %q", link.OriginalURL, targetURL)
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async click recording")
	}

	if recordedID.Load() != link.ID {
		t.Errorf("recorded ID = %d, want %d", recordedID.Load(), link.ID)
	}

	// Verify click was incremented in repo
	linkAfter, err := repo.GetBySlug(context.Background(), res.Slug)
	if err != nil {
		t.Fatalf("GetBySlug: %v", err)
	}
	if linkAfter.Clicks != 1 {
		t.Errorf("clicks = %d, want 1", linkAfter.Clicks)
	}
}

func TestServiceResolveNotFound(t *testing.T) {
	gen, _ := shortener.NewGenerator()
	repo := newInMemoryRepo(gen)
	svc := shortener.NewService(repo, "")

	_, err := svc.Resolve(context.Background(), "nonexistent")
	if !errors.Is(err, shortener.ErrNotFound) {
		t.Errorf("error = %v, want %v", err, shortener.ErrNotFound)
	}

	_, err = svc.Resolve(context.Background(), "")
	if !errors.Is(err, shortener.ErrInvalidSlug) {
		t.Errorf("error = %v, want %v", err, shortener.ErrInvalidSlug)
	}
}
