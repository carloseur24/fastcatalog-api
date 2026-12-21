// Package postgres implements the shortener persistence adapter.
package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	platformpg "github.com/carloseur24/fastcatalog-api/internal/platform/pg"
	"github.com/carloseur24/fastcatalog-api/internal/shortener"
)

// Repository is the PostgreSQL shortener adapter.
type Repository struct {
	db  platformpg.DB
	gen *shortener.Generator
}

// NewRepository constructs a PostgreSQL shortener repository.
func NewRepository(db platformpg.DB, gen *shortener.Generator) *Repository {
	return &Repository{
		db:  db,
		gen: gen,
	}
}

const linkColumns = `id, tenant_id, slug, original_url, clicks, created_at, updated_at`

func scanLink(row pgx.Row) (*shortener.ShortLink, error) {
	var l shortener.ShortLink
	err := row.Scan(&l.ID, &l.TenantID, &l.Slug, &l.OriginalURL, &l.Clicks, &l.CreatedAt, &l.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// GetOrCreate retrieves an existing short link for the tenant and URL,
// or allocates a sequence ID, generates a slug, and inserts the record.
func (r *Repository) GetOrCreate(ctx context.Context, tenantID uuid.UUID, originalURL string) (*shortener.ShortLink, error) {
	existing, err := scanLink(r.db.QueryRow(ctx, `
		SELECT `+linkColumns+`
		  FROM short_links
		 WHERE tenant_id = $1 AND original_url = $2`, tenantID, originalURL))
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("lookup existing short link: %w", err)
	}

	var nextID uint64
	if err := r.db.QueryRow(ctx, `SELECT nextval('short_links_id_seq')`).Scan(&nextID); err != nil {
		return nil, fmt.Errorf("advance sequence: %w", err)
	}

	slug, err := r.gen.EncodeID(nextID)
	if err != nil {
		return nil, fmt.Errorf("encode slug: %w", err)
	}

	inserted, err := scanLink(r.db.QueryRow(ctx, `
		INSERT INTO short_links (id, tenant_id, slug, original_url)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, original_url) DO UPDATE
		   SET updated_at = short_links.updated_at
		RETURNING `+linkColumns, nextID, tenantID, slug, originalURL))
	if err != nil {
		// Concurrent insert fallback: query existing row
		if fallback, qErr := scanLink(r.db.QueryRow(ctx, `
			SELECT `+linkColumns+`
			  FROM short_links
			 WHERE tenant_id = $1 AND original_url = $2`, tenantID, originalURL)); qErr == nil {
			return fallback, nil
		}
		return nil, fmt.Errorf("insert short link: %w", err)
	}

	return inserted, nil
}

// GetBySlug resolves a short link by its slug across tenants for public redirection.
func (r *Repository) GetBySlug(ctx context.Context, slug string) (*shortener.ShortLink, error) {
	link, err := scanLink(r.db.QueryRow(ctx, `
		SELECT `+linkColumns+`
		  FROM short_links
		 WHERE slug = $1`, slug))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, shortener.ErrNotFound
		}
		return nil, fmt.Errorf("get short link by slug: %w", err)
	}
	return link, nil
}

// RecordClick increments the click counter for the link with the specified ID.
func (r *Repository) RecordClick(ctx context.Context, id uint64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := r.db.Exec(ctx, `
		UPDATE short_links
		   SET clicks = clicks + 1,
		       updated_at = now()
		 WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("record click: %w", err)
	}
	return nil
}
