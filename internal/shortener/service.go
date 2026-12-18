package shortener

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// maxConcurrentClickWrites bounds detached click-counter writes so a public
// redirect burst cannot spawn unbounded goroutines.
const maxConcurrentClickWrites = 8

// Service coordinates short link generation, resolution, and click tracking.
type Service struct {
	repo         Repository
	baseURL      string
	asyncClickFn func(id uint64)
	clickSlots   chan struct{}
}

// NewService instantiates a shortener Service.
func NewService(repo Repository, baseURL string) *Service {
	s := &Service{
		repo:       repo,
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		clickSlots: make(chan struct{}, maxConcurrentClickWrites),
	}
	s.asyncClickFn = func(id uint64) {
		select {
		case s.clickSlots <- struct{}{}:
		default:
			return // drop the click rather than pile up goroutines
		}
		go func() {
			defer func() { <-s.clickSlots }()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.repo.RecordClick(ctx, id)
		}()
	}
	return s
}

// SetAsyncClickFn overrides the asynchronous click recorder (useful in tests).
func (s *Service) SetAsyncClickFn(fn func(id uint64)) {
	s.asyncClickFn = fn
}

// Shorten validates an input URL, retrieves or creates a ShortLink, and returns
// the formatted ShortenedLink including the full short URL.
func (s *Service) Shorten(ctx context.Context, tenantID uuid.UUID, input CreateLinkInput, reqHost string) (*ShortenedLink, error) {
	if tenantID == uuid.Nil {
		return nil, fmt.Errorf("%w: missing tenant id", ErrInvalidURL)
	}

	validURL, err := ValidateURL(input.OriginalURL)
	if err != nil {
		return nil, err
	}

	link, err := s.repo.GetOrCreate(ctx, tenantID, validURL)
	if err != nil {
		return nil, fmt.Errorf("get or create short link: %w", err)
	}

	shortURL := s.buildShortURL(link.Slug, reqHost)
	return &ShortenedLink{
		Slug:        link.Slug,
		ShortURL:    shortURL,
		OriginalURL: link.OriginalURL,
	}, nil
}

// Resolve looks up a short link by slug and asynchronously increments its click counter.
func (s *Service) Resolve(ctx context.Context, slug string) (*ShortLink, error) {
	trimmedSlug := strings.TrimSpace(slug)
	if trimmedSlug == "" {
		return nil, ErrInvalidSlug
	}

	link, err := s.repo.GetBySlug(ctx, trimmedSlug)
	if err != nil {
		return nil, err
	}

	if s.asyncClickFn != nil {
		s.asyncClickFn(link.ID)
	}

	return link, nil
}

func (s *Service) buildShortURL(slug string, reqHost string) string {
	if s.baseURL != "" {
		return fmt.Sprintf("%s/s/%s", s.baseURL, slug)
	}
	if reqHost != "" {
		trimmedHost := strings.TrimSpace(reqHost)
		if strings.HasPrefix(trimmedHost, "http://") || strings.HasPrefix(trimmedHost, "https://") {
			return fmt.Sprintf("%s/s/%s", strings.TrimRight(trimmedHost, "/"), slug)
		}
		scheme := "https"
		if strings.HasPrefix(trimmedHost, "localhost") || strings.HasPrefix(trimmedHost, "127.0.0.1") {
			scheme = "http"
		}
		return fmt.Sprintf("%s://%s/s/%s", scheme, trimmedHost, slug)
	}
	return "/s/" + slug
}
