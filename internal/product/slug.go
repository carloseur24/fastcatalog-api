package product

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// MaxSlugLength bounds a product slug so a long marketing name cannot make an
// ugly URL. It mirrors MAX_PRODUCT_SLUG_LENGTH in the storefront.
const MaxSlugLength = 80

// NormalizeSlug folds arbitrary text into the canonical product-slug shape:
// accents dropped, lowercase, every non-[a-z0-9] run collapsed to one hyphen,
// leading/trailing/repeated hyphens removed and the result cut at the last
// whole word at or below MaxSlugLength.
//
// This is deliberately separate from textutil.Slugify: that helper upper-cases
// and truncates at 28 characters because it derives SKUs and category slugs.
// Changing it would churn product identifiers, so product slugs get their own
// normalizer.
func NormalizeSlug(value string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range norm.NFD.String(value) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		r = unicode.ToLower(r)
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return clampSlug(strings.Trim(b.String(), "-"), MaxSlugLength)
}

// SlugFromName returns a non-empty base slug for a product name. A name that
// folds to nothing (emoji, non-Latin script, punctuation) becomes "producto".
func SlugFromName(name string) string {
	if slug := NormalizeSlug(name); slug != "" {
		return slug
	}
	return "producto"
}

// UniqueSlug returns a slug that is not in taken, suffixing -2, -3, … while
// keeping the whole value at or below MaxSlugLength. The time suffix is a last
// resort for a pathological catalog and is still bounded.
func UniqueSlug(base string, taken map[string]bool) string {
	slug := NormalizeSlug(base)
	if slug == "" {
		slug = "producto"
	}
	if !taken[slug] {
		return slug
	}
	for counter := 2; counter < 1000; counter++ {
		suffix := fmt.Sprintf("-%d", counter)
		candidate := clampSlug(slug, MaxSlugLength-len(suffix)) + suffix
		if !taken[candidate] {
			return candidate
		}
	}
	suffix := fmt.Sprintf("-%d", time.Now().UnixNano())
	return clampSlug(slug, MaxSlugLength-len(suffix)) + suffix
}

// clampSlug cuts at the last whole word when possible, then trims a dangling
// dash. Slugs are ASCII by construction, so byte slicing is rune-safe here.
func clampSlug(value string, limit int) string {
	if limit < 1 {
		limit = 1
	}
	if len(value) <= limit {
		return value
	}
	clipped := value[:limit]
	if lastDash := strings.LastIndex(clipped, "-"); lastDash > 0 {
		clipped = clipped[:lastDash]
	}
	return strings.TrimRight(clipped, "-")
}
