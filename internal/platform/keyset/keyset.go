// Package keyset encodes opaque keyset pagination cursors.
package keyset

import (
	"encoding/base64"
	"encoding/json"
)

// Encode serializes cursor parts as an opaque URL-safe string.
func Encode(values ...string) string {
	raw, _ := json.Marshal(values)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Decode parses a cursor produced by Encode.
func Decode(raw string) ([]string, bool) {
	if raw == "" {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, false
	}
	var values []string
	if err := json.Unmarshal(decoded, &values); err != nil {
		return nil, false
	}
	return values, true
}
