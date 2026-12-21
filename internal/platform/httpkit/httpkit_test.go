package httpkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
)

func decodeRequest(t *testing.T, contentType, body string, target any) error {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	return DecodeJSON(rec, req, target)
}

func TestDecodeJSONAcceptsApplicationJSON(t *testing.T) {
	var body struct {
		Name string `json:"name"`
	}
	err := decodeRequest(t, "application/json; charset=utf-8", `{"name":"uno"}`, &body)
	if err != nil {
		t.Fatalf("DecodeJSON: %v", err)
	}
	if body.Name != "uno" {
		t.Fatalf("name = %q", body.Name)
	}
}

func TestDecodeJSONRejectsWrongContentType(t *testing.T) {
	for _, contentType := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		var body map[string]any
		err := decodeRequest(t, contentType, `{"name":"uno"}`, &body)
		if !apierr.Is(err, apierr.KindValidation) {
			t.Fatalf("Content-Type %q: err = %v, want validation", contentType, err)
		}
		apiErr := apierr.From(err)
		if apiErr.HTTPStatus() != http.StatusUnsupportedMediaType {
			t.Errorf("Content-Type %q: status = %d, want 415", contentType, apiErr.HTTPStatus())
		}
	}
}

func TestDecodeJSONRejectsOversizedBody(t *testing.T) {
	oversized := `{"name":"` + strings.Repeat("a", MaxBodyBytes+1) + `"}`
	var body map[string]any
	err := decodeRequest(t, "application/json", oversized, &body)
	if err == nil {
		t.Fatal("DecodeJSON accepted an oversized body")
	}
	apiErr := apierr.From(err)
	if apiErr.HTTPStatus() != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", apiErr.HTTPStatus())
	}
}

func TestDecodeJSONRejectsTrailingJSON(t *testing.T) {
	var body map[string]any
	err := decodeRequest(t, "application/json", `{"name":"uno"}{"name":"dos"}`, &body)
	if !apierr.Is(err, apierr.KindValidation) {
		t.Fatalf("err = %v, want validation", err)
	}
}

func TestDecodeJSONRejectsUnknownFields(t *testing.T) {
	var body struct {
		Name string `json:"name"`
	}
	err := decodeRequest(t, "application/json", `{"name":"uno","extra":true}`, &body)
	if !apierr.Is(err, apierr.KindValidation) {
		t.Fatalf("err = %v, want validation", err)
	}
}

func TestDecodeJSONRejectsEmptyBody(t *testing.T) {
	var body map[string]any
	err := decodeRequest(t, "application/json", "", &body)
	if !apierr.Is(err, apierr.KindValidation) {
		t.Fatalf("err = %v, want validation", err)
	}
}

func TestParseLimitBoundaries(t *testing.T) {
	cases := []struct {
		raw      string
		fallback int
		want     int
	}{
		{"", 50, 50},
		{"0", 50, 50},
		{"-1", 50, 50},
		{"abc", 50, 50},
		{"1", 50, 1},
		{"499", 50, 499},
		{"500", 50, 500},
		{"501", 50, 500},
		{"9999", 50, 500},
	}
	for _, tc := range cases {
		if got := ParseLimit(tc.raw, tc.fallback, 500); got != tc.want {
			t.Errorf("ParseLimit(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestNextCursorOnlyWhenMoreRowsExist(t *testing.T) {
	items := []string{"a", "b", "c"}
	if got := NextCursor(items, 3, func(s string) string { return s }); got != "" {
		t.Errorf("NextCursor at boundary = %q, want empty", got)
	}
	if got := NextCursor(items, 2, func(s string) string { return s }); got != "b" {
		t.Errorf("NextCursor = %q, want b", got)
	}
	if got := NextCursor(nil, 2, func(s string) string { return s }); got != "" {
		t.Errorf("NextCursor(nil) = %q, want empty", got)
	}
}

func TestParseUUID(t *testing.T) {
	const valid = "00000000-0000-0000-0000-000000000001"
	if _, err := ParseUUID(valid, "product id"); err != nil {
		t.Fatalf("ParseUUID: %v", err)
	}
	_, err := ParseUUID("not-a-uuid", "product id")
	if !apierr.Is(err, apierr.KindValidation) {
		t.Fatalf("err = %v, want validation", err)
	}
}
