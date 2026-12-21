package product

import (
	"strings"
	"testing"
)

func TestNormalizeSlug(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"accents case and separators", "  PlayStation 3 — Slim (500GB) ", "playstation-3-slim-500gb"},
		{"slash and accents", "Cámara / Teléfono", "camara-telefono"},
		{"uppercase and ñ", "ÑANDÚ PRO", "nandu-pro"},
		{"symbols collapse", "PS5 #1 100% & +", "ps5-1-100"},
		{"emoji separators", "emoji 🎮🔥 consola", "emoji-consola"},
		{"only punctuation", "???", ""},
		{"non-latin script", "日本語", ""},
		{"leading and trailing dashes", "---iPhone SE---", "iphone-se"},
		{"repeated dashes", "a --  b", "a-b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeSlug(tt.input); got != tt.want {
				t.Fatalf("NormalizeSlug(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSlugFromNameFallsBackToProducto(t *testing.T) {
	if got := SlugFromName("???"); got != "producto" {
		t.Fatalf("SlugFromName(???) = %q, want producto", got)
	}
	if got := SlugFromName("CONSOLA PS2"); got != "consola-ps2" {
		t.Fatalf("SlugFromName(CONSOLA PS2) = %q, want consola-ps2", got)
	}
}

func TestNormalizeSlugBoundsLongNames(t *testing.T) {
	long := strings.Repeat("x", 120)
	if got := NormalizeSlug(long); len(got) != MaxSlugLength {
		t.Fatalf("len = %d, want %d", len(got), MaxSlugLength)
	}

	withWords := strings.Repeat("a", 70) + "-superlongword"
	if got := NormalizeSlug(withWords); got != strings.Repeat("a", 70) {
		t.Fatalf("word-boundary slug = %q", got)
	}
}

func TestUniqueSlug(t *testing.T) {
	taken := map[string]bool{}
	first := UniqueSlug("PS3 Slim", taken)
	if first != "ps3-slim" {
		t.Fatalf("first = %q", first)
	}
	taken[first] = true
	if second := UniqueSlug("PS3 Slim", taken); second != "ps3-slim-2" {
		t.Fatalf("second = %q", second)
	}
	taken["ps3-slim-2"] = true
	if third := UniqueSlug("PS3 Slim", taken); third != "ps3-slim-3" {
		t.Fatalf("third = %q", third)
	}
}

func TestUniqueSlugKeepsSuffixInsideBound(t *testing.T) {
	base := strings.Repeat("x", MaxSlugLength)
	taken := map[string]bool{base: true}
	got := UniqueSlug(base, taken)
	if len(got) != MaxSlugLength {
		t.Fatalf("len = %d, want %d (%q)", len(got), MaxSlugLength, got)
	}
	if !strings.HasSuffix(got, "-2") {
		t.Fatalf("got %q, want -2 suffix", got)
	}
}
