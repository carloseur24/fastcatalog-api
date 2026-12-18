package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
)

func TestContractShortenerCreateAndRedirect(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "viewer@example.com", "viewer password", auth.RoleViewer)
	viewer := cookieFrom(t, h.login(t, "viewer@example.com", "viewer password"))

	targetURL := "https://fenixsoft.com/product/harina-pan-1kg"

	// 1. Create short link
	created := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"`+targetURL+`"}`, viewer, "")
	requireStatus(t, created, http.StatusCreated, "create short link")
	requireContentType(t, created, jsonContentType, "create short link")
	requireNoStore(t, created, "create short link")

	body := decodeObject(t, created, "create short link")
	slug, ok := body["slug"].(string)
	if !ok || len(slug) < 6 {
		t.Fatalf("expected valid slug with min length 6, got %v", body["slug"])
	}
	shortURL, ok := body["short_url"].(string)
	if !ok || !strings.HasSuffix(shortURL, "/s/"+slug) {
		t.Fatalf("expected short_url ending with /s/%s, got %v", slug, body["short_url"])
	}
	if body["original_url"] != targetURL {
		t.Errorf("original_url = %v, want %q", body["original_url"], targetURL)
	}

	// 2. Idempotent link reuse
	duplicate := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"`+targetURL+`"}`, viewer, "")
	requireStatus(t, duplicate, http.StatusCreated, "duplicate short link")
	dupBody := decodeObject(t, duplicate, "duplicate short link")
	if dupBody["slug"] != slug {
		t.Errorf("duplicate slug = %v, want %q", dupBody["slug"], slug)
	}

	// 3. Public redirect (no authentication cookie)
	redirect := h.do(http.MethodGet, "/s/"+slug, "", nil, "")
	requireStatus(t, redirect, http.StatusFound, "public redirect")
	if loc := redirect.Header().Get("Location"); loc != targetURL {
		t.Errorf("Location = %q, want %q", loc, targetURL)
	}

	// 4. Click tracking: verify clicks recorded in DB
	var clicks int64
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		err := h.pool.QueryRow(context.Background(),
			`SELECT clicks FROM short_links WHERE slug = $1`, slug).Scan(&clicks)
		if err == nil && clicks > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if clicks != 1 {
		t.Errorf("recorded clicks = %d, want 1", clicks)
	}
}

func TestContractShortenerValidation(t *testing.T) {
	h := newHarness(t)
	h.createUser(t, "cashier@example.com", "cashier pass", auth.RoleCashier)
	cashier := cookieFrom(t, h.login(t, "cashier@example.com", "cashier pass"))

	// Unauthorized without session cookie
	unauth := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"https://fenixsoft.com/test"}`, nil, "")
	requireProblem(t, unauth, http.StatusUnauthorized, "unauthorized", "anonymous short-links")

	cases := []struct {
		name string
		body string
	}{
		{"empty url", `{"url":""}`},
		{"invalid scheme", `{"url":"ftp://example.com/file"}`},
		{"relative url", `{"url":"/catalog/item"}`},
		{"recursive self redirect", `{"url":"https://fenixsoft.com/s/abcdef"}`},
		{"malformed json", `not a json`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := h.do(http.MethodPost, "/v1/short-links", tc.body, cashier, "")
			requireProblem(t, res, http.StatusBadRequest, "bad_request", tc.name)
		})
	}
}

func TestContractShortenerRedirectNotFound(t *testing.T) {
	h := newHarness(t)

	res := h.do(http.MethodGet, "/s/nonexistent999", "", nil, "")
	requireProblem(t, res, http.StatusNotFound, "not_found", "nonexistent slug")
}

func TestContractShortenerAcceptsAPIToken(t *testing.T) {
	h := newHarness(t)
	token := h.createAPIToken(t, "storefront", []string{auth.ScopeShortLinksWrite}, nil)

	targetURL := "https://fenixsoft.com/product/app-token-short"
	created := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"`+targetURL+`"}`, nil, token)
	requireStatus(t, created, http.StatusCreated, "app token short link")

	body := decodeObject(t, created, "app token short link")
	if body["original_url"] != targetURL {
		t.Errorf("original_url = %v, want %q", body["original_url"], targetURL)
	}
	if slug, ok := body["slug"].(string); !ok || len(slug) < 6 {
		t.Fatalf("expected a valid slug, got %v", body["slug"])
	}
}

func TestContractShortenerRejectsAPITokenWithoutScope(t *testing.T) {
	h := newHarness(t)
	token := h.createAPIToken(t, "wrong-scope", []string{auth.ScopeJobsRun}, nil)

	res := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"https://fenixsoft.com/product/wrong-scope"}`, nil, token)
	requireProblem(t, res, http.StatusForbidden, "forbidden", "app token without short-links scope")
}

func TestContractShortenerRejectsRevokedAPIToken(t *testing.T) {
	h := newHarness(t)
	token := h.createAPIToken(t, "revoked", []string{auth.ScopeShortLinksWrite}, nil)
	if !h.revokeAPIToken(t, "revoked") {
		t.Fatal("expected the token to be revoked")
	}

	res := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"https://fenixsoft.com/product/revoked"}`, nil, token)
	requireProblem(t, res, http.StatusUnauthorized, "unauthorized", "revoked app token")
}

func TestContractShortenerRejectsExpiredAPIToken(t *testing.T) {
	h := newHarness(t)
	expiry := time.Now().Add(time.Hour)
	token := h.createAPIToken(t, "expired", []string{auth.ScopeShortLinksWrite}, &expiry)
	if _, err := h.pool.Exec(context.Background(), `
		UPDATE api_tokens SET expires_at = now() - interval '1 minute'
		 WHERE name = $1`, "expired"); err != nil {
		t.Fatalf("expire token: %v", err)
	}

	res := h.do(http.MethodPost, "/v1/short-links",
		`{"url":"https://fenixsoft.com/product/expired"}`, nil, token)
	requireProblem(t, res, http.StatusUnauthorized, "unauthorized", "expired app token")
}
