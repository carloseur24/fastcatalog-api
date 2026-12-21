package shortener

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// MaxURLLength is the maximum allowed length of an original URL.
	MaxURLLength = 2048
)

var (
	// ErrInvalidURL indicates the supplied URL string could not be parsed or lacks scheme/host.
	ErrInvalidURL = errors.New("invalid url")
	// ErrURLTooLong indicates the original URL exceeds MaxURLLength bytes.
	ErrURLTooLong = errors.New("url exceeds maximum length of 2048 characters")
	// ErrRecursiveURL indicates the original URL targets an internal short link path (/s/).
	ErrRecursiveURL = errors.New("recursive short link redirect is not allowed")
	// ErrNotFound indicates no short link exists for the given slug.
	ErrNotFound = errors.New("short link not found")
)

// ShortLink is the domain entity representing a shortened URL mapping.
type ShortLink struct {
	ID          uint64    `json:"id"`
	TenantID    uuid.UUID `json:"tenant_id"`
	Slug        string    `json:"slug"`
	OriginalURL string    `json:"original_url"`
	Clicks      int64     `json:"clicks"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CreateLinkInput represents the command payload for creating or retrieving a short link.
type CreateLinkInput struct {
	OriginalURL string `json:"url"`
}

// ShortenedLink is the presentation model returned to API clients.
type ShortenedLink struct {
	Slug        string `json:"slug"`
	ShortURL    string `json:"short_url"`
	OriginalURL string `json:"original_url"`
}

// ValidateURL performs strict validation on the original URL:
// - Non-empty and at most MaxURLLength characters
// - Valid absolute URI with http or https scheme
// - Non-empty host
// - Does not point to an internal short link path (/s or /s/*)
func ValidateURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: url cannot be empty", ErrInvalidURL)
	}
	if len(trimmed) > MaxURLLength {
		return "", ErrURLTooLong
	}

	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%w: must be an absolute URL with host", ErrInvalidURL)
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: scheme must be http or https", ErrInvalidURL)
	}

	if strings.ContainsAny(u.Host, " \t\r\n") {
		return "", fmt.Errorf("%w: host contains invalid characters", ErrInvalidURL)
	}

	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath == "/s" || strings.HasPrefix(u.Path, "/s/") {
		return "", ErrRecursiveURL
	}

	return u.String(), nil
}
