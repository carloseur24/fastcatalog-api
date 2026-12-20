// Package apierr defines the error taxonomy shared by the HTTP transport and
// the application services, and maps it to RFC 9457 problem details.
package apierr

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/carloseur24/fastcatalog-api/internal/platform/reqctx"
)

// Kind is the stable class of an API error.
type Kind string

const (
	KindValidation   Kind = "validation"
	KindNotFound     Kind = "not_found"
	KindConflict     Kind = "conflict"
	KindForbidden    Kind = "forbidden"
	KindUnauthorized Kind = "unauthorized"
	KindUnavailable  Kind = "unavailable"
	KindInternal     Kind = "internal"
	KindRateLimited  Kind = "rate_limited"
)

// Error is an application error that knows its wire code, title and status.
type Error struct {
	Kind   Kind
	Status int
	Code   string
	Title  string
	Detail string
	Cause  error
}

// Error implements error.
func (e *Error) Error() string {
	if e.Detail != "" {
		return e.Title + ": " + e.Detail
	}
	return e.Title
}

// Unwrap exposes the underlying cause for errors.Is/errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// HTTPStatus returns the explicit status or the kind's default.
func (e *Error) HTTPStatus() int {
	if e.Status != 0 {
		return e.Status
	}
	return statusFor(e.Kind)
}

func statusFor(kind Kind) int {
	switch kind {
	case KindValidation:
		return http.StatusBadRequest
	case KindNotFound:
		return http.StatusNotFound
	case KindConflict:
		return http.StatusConflict
	case KindForbidden:
		return http.StatusForbidden
	case KindUnauthorized:
		return http.StatusUnauthorized
	case KindUnavailable:
		return http.StatusServiceUnavailable
	case KindRateLimited:
		return http.StatusTooManyRequests
	case KindInternal:
		return http.StatusInternalServerError
	default:
		return http.StatusInternalServerError
	}
}

// New builds an error of the given kind.
func New(kind Kind, code, title string) *Error {
	return &Error{Kind: kind, Code: code, Title: title}
}

// Validation builds a 400 error.
func Validation(code, title string) *Error { return New(KindValidation, code, title) }

// NotFound builds a 404 error.
func NotFound(code, title string) *Error { return New(KindNotFound, code, title) }

// Conflict builds a 409 error.
func Conflict(code, title string) *Error { return New(KindConflict, code, title) }

// Forbidden builds a 403 error.
func Forbidden(code, title string) *Error { return New(KindForbidden, code, title) }

// Unauthorized builds a 401 error.
func Unauthorized(code, title string) *Error { return New(KindUnauthorized, code, title) }

// Unavailable builds a 503 error.
func Unavailable(code, title string) *Error { return New(KindUnavailable, code, title) }

// RateLimited builds a 429 error.
func RateLimited(code, title string) *Error { return New(KindRateLimited, code, title) }

// Internal builds a 500 error and retains the cause for logging.
func Internal(title string, cause error) *Error {
	return &Error{Kind: KindInternal, Code: "internal", Title: title, Cause: cause}
}

// PayloadTooLarge builds a 413 error.
func PayloadTooLarge(title string) *Error {
	e := Validation("payload_too_large", title)
	e.Status = http.StatusRequestEntityTooLarge
	return e
}

// UnsupportedMediaType builds a 415 error.
func UnsupportedMediaType(title string) *Error {
	e := Validation("unsupported_media_type", title)
	e.Status = http.StatusUnsupportedMediaType
	return e
}

// WithDetail returns a copy with the human-readable detail set.
func (e *Error) WithDetail(detail string) *Error {
	clone := *e
	clone.Detail = detail
	return &clone
}

// Is reports whether err is an *Error of the given kind.
func Is(err error, kind Kind) bool {
	var target *Error
	return errors.As(err, &target) && target.Kind == kind
}

// From maps any error to an *Error. Unknown errors become internal errors.
func From(err error) *Error {
	if err == nil {
		return Internal("internal error", nil)
	}
	var target *Error
	if errors.As(err, &target) {
		return target
	}
	return Internal("internal error", err)
}

// Problem is the RFC 9457 representation written to clients.
type Problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail,omitempty"`
	Code      string `json:"code"`
	Instance  string `json:"instance,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// Write maps err to problem+json and writes it.
func Write(w http.ResponseWriter, r *http.Request, err error) {
	apiErr := From(err)
	if apiErr.Kind == KindInternal {
		reqctx.Logger(r.Context(), slog.Default()).Error("request failed",
			"error", apiErr.Cause, "title", apiErr.Title, "route", reqctx.From(r.Context()).Route)
	}

	problem := Problem{
		Type:      "about:blank",
		Title:     apiErr.Title,
		Status:    apiErr.HTTPStatus(),
		Detail:    apiErr.Detail,
		Code:      apiErr.Code,
		Instance:  r.URL.Path,
		RequestID: reqctx.RequestID(r.Context()),
	}

	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(problem.Status)
	_ = json.NewEncoder(w).Encode(problem)
}
