package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestLimiterAllowsWithinWindowAndResets(t *testing.T) {
	limiter := NewLimiter(2, time.Minute)
	first := limiter.Allow("key")
	second := limiter.Allow("key")
	if !first || !second {
		t.Fatal("first two attempts must pass")
	}
	if limiter.Allow("key") {
		t.Fatal("third attempt must be limited")
	}
	limiter.Reset("key")
	if !limiter.Allow("key") {
		t.Fatal("attempt after Reset must pass")
	}
}

func TestLimiterWindowExpires(t *testing.T) {
	limiter := NewLimiter(1, time.Millisecond)
	if !limiter.Allow("key") {
		t.Fatal("first attempt must pass")
	}
	if limiter.Allow("key") {
		t.Fatal("second attempt must be limited")
	}
	time.Sleep(5 * time.Millisecond)
	if !limiter.Allow("key") {
		t.Fatal("attempt after the window must pass")
	}
}

func TestLimiterBoundsItsMap(t *testing.T) {
	limiter := NewLimiter(1, time.Minute)
	limiter.maxEntries = 10
	for i := 0; i < 100; i++ {
		limiter.Allow(string(rune('a' + i%26)))
	}
	limiter.mu.Lock()
	size := len(limiter.hits)
	limiter.mu.Unlock()
	if size > 10 {
		t.Fatalf("limiter map grew to %d entries, want <= 10", size)
	}
}

func TestClientIPIgnoresForwardedHeadersFromUntrustedPeers(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
	req.RemoteAddr = "203.0.113.10:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.1")
	req.Header.Set("CF-Connecting-IP", "198.51.100.2")

	if got := clientIP(req, nil); got != "203.0.113.10" {
		t.Fatalf("clientIP = %q, want the remote peer", got)
	}
}

func TestClientIPHonoursForwardedHeadersFromTrustedProxy(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.5")

	trusted := mustPrefixes(t, "127.0.0.1/32")
	if got := clientIP(req, trusted); got != "203.0.113.5" {
		t.Fatalf("clientIP = %q, want the rightmost proxy-appended address 203.0.113.5", got)
	}

	req.Header.Set("CF-Connecting-IP", "198.51.100.2")
	if got := clientIP(req, trusted); got != "198.51.100.2" {
		t.Fatalf("clientIP = %q, want CF-Connecting-IP", got)
	}
}

func mustPrefixes(t *testing.T, raw ...string) []netip.Prefix {
	t.Helper()
	prefixes := make([]netip.Prefix, 0, len(raw))
	for _, value := range raw {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			t.Fatalf("parse prefix %q: %v", value, err)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes
}
