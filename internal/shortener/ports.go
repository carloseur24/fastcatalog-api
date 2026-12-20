package shortener

import (
	"context"

	"github.com/google/uuid"
)

// Repository defines the storage contract for short links.
type Repository interface {
	// GetOrCreate returns an existing ShortLink for the given tenant and URL,
	// or creates and persists a new one.
	GetOrCreate(ctx context.Context, tenantID uuid.UUID, originalURL string) (*ShortLink, error)

	// GetBySlug resolves a short link by its unique slug for public redirection.
	// Returns ErrNotFound if no link with this slug exists.
	GetBySlug(ctx context.Context, slug string) (*ShortLink, error)

	// RecordClick increments the total click count for a short link.
	RecordClick(ctx context.Context, id uint64) error
}
