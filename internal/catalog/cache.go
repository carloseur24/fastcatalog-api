package catalog

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Cache keeps one snapshot per tenant in memory. Reads never touch PostgreSQL
// while the entry is fresh; writes invalidate it through LISTEN/NOTIFY.
type Cache struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
	ttl    time.Duration

	mu      sync.Mutex
	entries map[uuid.UUID]*entry
}

type entry struct {
	snapshot *Snapshot
	loadedAt time.Time
}

// NewCache builds a cache with a safety TTL (the notify path is the real
// invalidation, the TTL only covers a missed notification).
func NewCache(pool *pgxpool.Pool, logger *slog.Logger, ttl time.Duration) *Cache {
	if logger == nil {
		logger = slog.Default()
	}
	return &Cache{
		pool:    pool,
		logger:  logger,
		ttl:     ttl,
		entries: map[uuid.UUID]*entry{},
	}
}

// Get returns the snapshot, loading it at most once per invalidation.
func (c *Cache) Get(ctx context.Context, tenantID uuid.UUID) (*Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if current, ok := c.entries[tenantID]; ok && time.Since(current.loadedAt) < c.ttl {
		return current.snapshot, nil
	}

	snapshot, err := Load(ctx, c.pool, tenantID)
	if err != nil {
		return nil, err
	}
	c.entries[tenantID] = &entry{snapshot: snapshot, loadedAt: time.Now()}
	return snapshot, nil
}

// Invalidate drops a tenant's snapshot.
func (c *Cache) Invalidate(tenantID uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, tenantID)
}

// Len reports how many tenants are cached (tests and metrics).
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Listen subscribes to catalog_changed and invalidates the matching tenant.
// It reconnects with backoff; the process keeps serving from the TTL meanwhile.
func (c *Cache) Listen(ctx context.Context, dsn string) {
	backoff := time.Second
	for {
		if err := c.listenOnce(ctx, dsn); err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Warn("catalog listener disconnected", "error", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (c *Cache) listenOnce(ctx context.Context, dsn string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()

	if _, err := conn.Exec(ctx, "LISTEN catalog_changed"); err != nil {
		return err
	}

	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		tenantID, err := uuid.Parse(notification.Payload)
		if err != nil {
			c.logger.Warn("catalog notification has an invalid tenant", "payload", notification.Payload)
			continue
		}
		c.Invalidate(tenantID)
	}
}
