// Package textutil holds small text helpers shared by domain adapters.
package textutil

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Slugify upper-cases an accent-folded, punctuation-free value and joins its
// words with hyphens. It mirrors the SKU generator used by the TypeScript
// worker, so re-imports keep the same identifiers.
func Slugify(value string) string {
	decomposed := norm.NFD.String(value)
	var b strings.Builder
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == ' ' || r == '-' {
			b.WriteRune(r)
		}
	}
	fields := strings.Fields(strings.TrimSpace(b.String()))
	out := strings.ToUpper(strings.Join(fields, "-"))
	if len(out) > 28 {
		out = out[:28]
	}
	return strings.Trim(out, "-")
}
