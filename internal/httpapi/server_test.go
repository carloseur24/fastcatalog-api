package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakePinger struct {
	err error
}

func (f fakePinger) Ping(context.Context) error { return f.err }

func testHandler(p Pinger) http.Handler {
	return New(Deps{
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:      p,
		Limiter: NewLimiter(10, time.Minute),
	})
}

func TestHealthzAlwaysReportsOK(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil)

	testHandler(fakePinger{err: errors.New("database down")}).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("X-Request-Id"); got == "" {
		t.Error("X-Request-Id header is missing")
	}
}

func TestReadyzReportsUnavailableWhenDatabaseIsDown(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/readyz", nil)

	testHandler(fakePinger{err: errors.New("connection refused")}).ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestReadyzReportsReadyWhenDatabaseAnswers(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/readyz", nil)

	testHandler(fakePinger{}).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestUnknownRouteIs404(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/does-not-exist", nil)

	testHandler(fakePinger{}).ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestProtectedRoutesRejectAnonymousRequests(t *testing.T) {
	handler := testHandler(fakePinger{})
	for _, path := range []string{"/v1/auth/me", "/v1/admin/ping"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s status = %d, want 401", path, rec.Code)
		}
	}
}

func TestLoginRejectsForeignOrigin(t *testing.T) {
	handler := testHandler(fakePinger{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/auth/login", nil)
	req.Header.Set("Origin", "https://evil.example")
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestProblemCarriesRequestContextAndLogsRequestID(t *testing.T) {
	var logs bytes.Buffer
	handler := New(Deps{
		Logger:  slog.New(slog.NewJSONHandler(&logs, nil)),
		DB:      fakePinger{},
		Limiter: NewLimiter(10, time.Minute),
	})

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/auth/me", nil)
	req.Header.Set("X-Request-Id", "req-contract")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	var problem map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem["request_id"] != "req-contract" {
		t.Errorf("request_id = %v", problem["request_id"])
	}
	if problem["instance"] != "/v1/auth/me" {
		t.Errorf("instance = %v", problem["instance"])
	}
	if !strings.Contains(logs.String(), `"request_id":"req-contract"`) {
		t.Errorf("request log does not carry the request id: %s", logs.String())
	}
}
