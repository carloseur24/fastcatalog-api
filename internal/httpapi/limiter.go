package httpapi

import (
	"sync"
	"time"
)

// defaultLimiterEntries bounds the in-process map so a spoofed-IP flood cannot
// grow memory without limit.
const defaultLimiterEntries = 10000

// Limiter is a fixed-window attempt counter. It is deliberately in-process: one
// API instance is expected, and nginx already rate-limits at the edge.
type Limiter struct {
	mu         sync.Mutex
	max        int
	window     time.Duration
	maxEntries int
	hits       map[string]*bucket
}

type bucket struct {
	count int
	reset time.Time
}

// NewLimiter allows max attempts per window per key.
func NewLimiter(limit int, window time.Duration) *Limiter {
	return &Limiter{max: limit, window: window, maxEntries: defaultLimiterEntries, hits: map[string]*bucket{}}
}

// Allow records an attempt and reports whether it is within the budget.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()

	current, ok := l.hits[key]
	if ok && !now.After(current.reset) {
		current.count++
		return current.count <= l.max
	}

	// A new key needs a slot. Drop one arbitrary entry when the map is full;
	// deleting a random map entry is O(1) and keeps memory bounded.
	if !ok && len(l.hits) >= l.maxEntries {
		for existing := range l.hits {
			delete(l.hits, existing)
			break
		}
	}
	l.hits[key] = &bucket{count: 1, reset: now.Add(l.window)}
	return true
}

// Reset clears the budget for a key, used after a successful login.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}
