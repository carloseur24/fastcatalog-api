package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carloseur24/fastcatalog-api/internal/platform/reqctx"
)

func TestKindStatusMapping(t *testing.T) {
	cases := []struct {
		err    *Error
		status int
		code   string
	}{
		{Validation("bad_request", "bad"), http.StatusBadRequest, "bad_request"},
		{NotFound("not_found", "missing"), http.StatusNotFound, "not_found"},
		{Conflict("no_folios", "conflict"), http.StatusConflict, "no_folios"},
		{Forbidden("forbidden", "no"), http.StatusForbidden, "forbidden"},
		{Unauthorized("unauthorized", "no"), http.StatusUnauthorized, "unauthorized"},
		{Unavailable("unavailable", "later"), http.StatusServiceUnavailable, "unavailable"},
		{RateLimited("rate_limited", "slow"), http.StatusTooManyRequests, "rate_limited"},
		{Internal("boom", errors.New("cause")), http.StatusInternalServerError, "internal"},
	}
	for _, tc := range cases {
		if got := tc.err.HTTPStatus(); got != tc.status {
			t.Errorf("%s: status = %d, want %d", tc.code, got, tc.status)
		}
		if tc.err.Code != tc.code {
			t.Errorf("code = %q, want %q", tc.err.Code, tc.code)
		}
	}
}

func TestSpecialStatuses(t *testing.T) {
	if got := PayloadTooLarge("large").HTTPStatus(); got != http.StatusRequestEntityTooLarge {
		t.Errorf("PayloadTooLarge status = %d", got)
	}
	if got := UnsupportedMediaType("media").HTTPStatus(); got != http.StatusUnsupportedMediaType {
		t.Errorf("UnsupportedMediaType status = %d", got)
	}
}

func TestFromWrapsUnknownErrors(t *testing.T) {
	cause := errors.New("database exploded")
	mapped := From(cause)
	if mapped.Kind != KindInternal {
		t.Fatalf("kind = %q, want internal", mapped.Kind)
	}
	if !errors.Is(mapped, cause) {
		t.Fatal("From dropped the cause")
	}
	var target *Error
	if !errors.As(mapped, &target) {
		t.Fatal("From did not produce *Error")
	}
}

func TestWriteProducesRFC9457Problem(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/products/abc", nil)
	req = req.WithContext(reqctx.With(req.Context(), reqctx.Info{RequestID: "req-123"}))

	Write(rec, req, NotFound("not_found", "product not found").WithDetail("no such sku"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/problem+json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	var problem Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Type != "about:blank" || problem.Status != http.StatusNotFound ||
		problem.Code != "not_found" || problem.Title != "product not found" {
		t.Errorf("problem = %+v", problem)
	}
	if problem.Detail != "no such sku" {
		t.Errorf("detail = %q", problem.Detail)
	}
	if problem.Instance != "/v1/products/abc" {
		t.Errorf("instance = %q", problem.Instance)
	}
	if problem.RequestID != "req-123" {
		t.Errorf("request_id = %q", problem.RequestID)
	}
}

func TestWithDetailDoesNotMutateOriginal(t *testing.T) {
	base := Validation("bad_request", "bad")
	detailed := base.WithDetail("why")
	if base.Detail != "" {
		t.Fatalf("original detail = %q", base.Detail)
	}
	if detailed.Detail != "why" {
		t.Fatalf("copy detail = %q", detailed.Detail)
	}
}
