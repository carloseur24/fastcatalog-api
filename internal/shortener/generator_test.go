package shortener_test

import (
	"strings"
	"testing"

	"github.com/carloseur24/fastcatalog-api/internal/shortener"
)

func TestGeneratorRoundTrip(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	testIDs := []uint64{1, 2, 42, 100, 999, 123456, 1000000, 1000000000}
	for _, id := range testIDs {
		slug, err := gen.EncodeID(id)
		if err != nil {
			t.Fatalf("encode id %d: %v", id, err)
		}
		if len(slug) < 6 {
			t.Errorf("slug length %d for id %d is less than min 6", len(slug), id)
		}

		decoded, err := gen.DecodeSlug(slug)
		if err != nil {
			t.Fatalf("decode slug %q for id %d: %v", slug, id, err)
		}
		if decoded != id {
			t.Errorf("decoded %d != original %d", decoded, id)
		}
	}
}

func TestGeneratorUnambiguousAlphabet(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	ambiguous := []rune{'0', 'O', 'I', 'l', '1'}

	for id := uint64(1); id <= 5000; id++ {
		slug, err := gen.EncodeID(id)
		if err != nil {
			t.Fatalf("encode %d: %v", id, err)
		}
		for _, r := range ambiguous {
			if strings.ContainsRune(slug, r) {
				t.Fatalf("slug %q for id %d contains ambiguous character %c", slug, id, r)
			}
		}
	}
}

func TestGeneratorCollisionFree(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	seen := make(map[string]uint64, 10000)
	for id := uint64(1); id <= 10000; id++ {
		slug, err := gen.EncodeID(id)
		if err != nil {
			t.Fatalf("encode %d: %v", id, err)
		}
		if prevID, exists := seen[slug]; exists {
			t.Fatalf("collision detected! id %d and %d both produced slug %q", id, prevID, slug)
		}
		seen[slug] = id
	}
}

func TestGeneratorDecodeInvalid(t *testing.T) {
	gen, err := shortener.NewGenerator()
	if err != nil {
		t.Fatalf("NewGenerator: %v", err)
	}

	invalidSlugs := []string{
		"",
		" ",
		"000000",
		"invalid!!!",
		"abc", // too short to be valid sqids from minLength 6
	}

	for _, s := range invalidSlugs {
		_, err := gen.DecodeSlug(s)
		if err == nil {
			t.Errorf("expected error decoding invalid slug %q, got nil", s)
		}
	}
}
