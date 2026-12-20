package db

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// QueryCounter counts statements executed through the pool. Tests reset it,
// run one request and assert the count, which is how the "warm cache issues
// zero queries" guarantee is enforced.
type QueryCounter struct {
	n atomic.Int64
}

// TraceQueryStart implements pgx.QueryTracer.
func (c *QueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (c *QueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Reset zeroes the counter.
func (c *QueryCounter) Reset() { c.n.Store(0) }

// Count returns the number of statements since the last Reset.
func (c *QueryCounter) Count() int64 { return c.n.Load() }
