package shortener

import (
	"errors"
	"fmt"

	"github.com/sqids/sqids-go"
)

const (
	// DefaultAlphabet excludes visually ambiguous characters (0, O, I, l, 1).
	DefaultAlphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	// DefaultMinLength is the minimum slug length produced by the generator.
	DefaultMinLength = 6
)

var (
	// ErrInvalidSlug indicates a slug could not be decoded or is malformed.
	ErrInvalidSlug = errors.New("invalid or malformed slug")
)

// Generator wraps sqids.Sqids to produce and decode URL slugs from 64-bit integer IDs.
type Generator struct {
	sqids *sqids.Sqids
}

// NewGenerator returns a Generator configured with the default alphabet and minimum length.
func NewGenerator() (*Generator, error) {
	return NewGeneratorWithOptions(DefaultAlphabet, DefaultMinLength)
}

// NewGeneratorWithOptions creates a Generator with custom alphabet and minimum length.
func NewGeneratorWithOptions(alphabet string, minLength uint8) (*Generator, error) {
	sq, err := sqids.New(sqids.Options{
		Alphabet:  alphabet,
		MinLength: minLength,
	})
	if err != nil {
		return nil, fmt.Errorf("init sqids generator: %w", err)
	}
	return &Generator{sqids: sq}, nil
}

// EncodeID converts an unsigned 64-bit sequence ID into a short URL slug.
func (g *Generator) EncodeID(id uint64) (string, error) {
	slug, err := g.sqids.Encode([]uint64{id})
	if err != nil {
		return "", fmt.Errorf("encode id %d: %w", id, err)
	}
	return slug, nil
}

// DecodeSlug converts a short URL slug back to its integer sequence ID.
// It verifies that the slug canonically re-encodes to the same string to prevent
// tampering or alias confusion.
func (g *Generator) DecodeSlug(slug string) (uint64, error) {
	if slug == "" {
		return 0, ErrInvalidSlug
	}
	numbers := g.sqids.Decode(slug)
	if len(numbers) == 0 {
		return 0, ErrInvalidSlug
	}
	canonical, err := g.sqids.Encode(numbers)
	if err != nil || canonical != slug {
		return 0, ErrInvalidSlug
	}
	return numbers[0], nil
}
