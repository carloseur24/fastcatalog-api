// Package httpkit is the HTTP transport toolkit: strict JSON decoding,
// problem responses, parameter parsing and row collection.
package httpkit

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/carloseur24/fastcatalog-api/internal/platform/apierr"
)

// MaxBodyBytes bounds request bodies. Larger bodies produce 413.
const MaxBodyBytes = 1 << 20

// DecodeJSON decodes exactly one JSON object from an application/json body.
// It rejects other media types (415), oversized bodies (413), unknown fields
// and trailing JSON values (400).
func DecodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return apierr.UnsupportedMediaType("Content-Type must be application/json")
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" {
		return apierr.UnsupportedMediaType("Content-Type must be application/json")
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	defer func() { _ = r.Body.Close() }()

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return apierr.PayloadTooLarge("request body exceeds the size limit")
		}
		if errors.Is(err, io.EOF) {
			return apierr.Validation("bad_request", "request body is empty")
		}
		return apierr.Validation("bad_request", "invalid JSON body")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return apierr.Validation("bad_request", "request body must contain one JSON object")
	}
	return nil
}

// WriteJSON writes a JSON response with the shared no-store default.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// WriteProblem maps err to RFC 9457 problem details.
func WriteProblem(w http.ResponseWriter, r *http.Request, err error) {
	apierr.Write(w, r, err)
}

// ParseUUID parses a path parameter, returning a validation problem on failure.
func ParseUUID(value, label string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, apierr.Validation("bad_request", "invalid "+label)
	}
	return id, nil
}

// ParseTime accepts an RFC 3339 timestamp or a YYYY-MM-DD date.
func ParseTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// ParseLimit parses a positive limit, falling back on invalid values and
// capping it at max.
func ParseLimit(raw string, fallback, maxValue int) int {
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

// CloseRows closes rows; it exists so call sites consistently handle the
// deferred close in one place.
func CloseRows(rows pgx.Rows) { rows.Close() }

// CollectRows reads every row with scan and closes the result set.
func CollectRows[T any](rows pgx.Rows, scan pgx.RowToFunc[T]) ([]T, error) {
	defer rows.Close()
	return pgx.CollectRows(rows, scan)
}

// NextCursor returns the last key when more rows exist beyond limit.
func NextCursor[T any](items []T, limit int, key func(T) string) string {
	if len(items) <= limit {
		return ""
	}
	return key(items[limit-1])
}
