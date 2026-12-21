// Package migrate reads a Firestore snapshot and loads it into PostgreSQL.
//
// The snapshot is produced once by tools/firestore-snapshot.ts and never
// re-read from Firestore, so planning, applying and verifying cost no quota.
package migrate

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Manifest is the snapshot index written by the Node tool.
type Manifest struct {
	Project     string                    `json:"project"`
	StartedAt   string                    `json:"startedAt"`
	FinishedAt  *string                   `json:"finishedAt"`
	Collections map[string]CollectionMeta `json:"collections"`
}

// CollectionMeta describes one NDJSON file.
type CollectionMeta struct {
	LastID   *string `json:"lastId"`
	Count    int     `json:"count"`
	Complete bool    `json:"complete"`
	SHA256   string  `json:"sha256"`
}

// Snapshot is a directory of NDJSON files plus its manifest.
type Snapshot struct {
	Dir      string
	Manifest Manifest
}

// OpenSnapshot loads and validates the manifest.
func OpenSnapshot(dir string) (*Snapshot, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json")) //nolint:gosec // dir is the operator-supplied snapshot directory.
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}

	var manifest Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if manifest.Project == "" {
		return nil, errors.New("manifest has no project")
	}
	for name, meta := range manifest.Collections {
		if !meta.Complete {
			return nil, fmt.Errorf("collection %q is incomplete; re-run the snapshot with --resume", name)
		}
	}

	return &Snapshot{Dir: dir, Manifest: manifest}, nil
}

// Names returns the collection names in stable order.
func (s *Snapshot) Names() []string {
	names := make([]string, 0, len(s.Manifest.Collections))
	for name := range s.Manifest.Collections {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Count returns the manifest count for a collection.
func (s *Snapshot) Count(name string) int {
	return s.Manifest.Collections[name].Count
}

// Iterate streams one collection's records. It never buffers the whole file.
func (s *Snapshot) Iterate(name string, fn func(Record) error) error {
	file, err := os.Open(filepath.Join(s.Dir, name+".ndjson")) //nolint:gosec // s.Dir is the operator-supplied snapshot directory.
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var record Record
		if err := json.Unmarshal(line, &record); err != nil {
			return fmt.Errorf("parse %s line: %w", name, err)
		}
		if err := fn(record); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan %s: %w", name, err)
	}
	return nil
}

// Load reads a whole collection into memory. The catalog is small enough that
// this is simpler than keeping several iterators open in lockstep.
func (s *Snapshot) Load(name string) ([]Record, error) {
	var out []Record
	err := s.Iterate(name, func(r Record) error {
		out = append(out, r)
		return nil
	})
	return out, err
}

// Record is one Firestore document with its id preserved.
type Record map[string]any

// ID is the Firestore document id.
func (r Record) ID() string { return r.Str("$id") }

// Str reads a string field.
func (r Record) Str(key string) string {
	if v, ok := r[key].(string); ok {
		return v
	}
	return ""
}

// Has reports whether a field is present and non-nil.
func (r Record) Has(key string) bool {
	v, ok := r[key]
	return ok && v != nil
}

// Float reads a numeric field, tolerating integers and numeric strings.
func (r Record) Float(key string) float64 {
	switch v := r[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	case string:
		var f float64
		if _, err := fmt.Sscanf(v, "%f", &f); err == nil {
			return f
		}
	}
	return 0
}

// Int reads an integer field.
func (r Record) Int(key string) int { return int(r.Float(key)) }

// Strings reads a string array. It returns an empty slice, never nil, so a
// missing field cannot become a NULL in a NOT NULL column.
func (r Record) Strings(key string) []string {
	raw, ok := r[key].([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Object reads a nested object.
func (r Record) Object(key string) map[string]any {
	if v, ok := r[key].(map[string]any); ok {
		return v
	}
	return nil
}

// ObjectSlice reads an array of objects.
func (r Record) ObjectSlice(key string) []Record {
	raw, ok := r[key].([]any)
	if !ok {
		return nil
	}
	out := make([]Record, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, Record(m))
		}
	}
	return out
}

// Time reads a timestamp field stored either as an ISO string or as the
// snapshot's {"$timestamp": "..."} envelope.
func (r Record) Time(key string) (time.Time, bool) {
	switch v := r[key].(type) {
	case string:
		return parseTime(v)
	case map[string]any:
		if raw, ok := v["$timestamp"].(string); ok {
			return parseTime(raw)
		}
	}
	return time.Time{}, false
}

func parseTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// MinorUnits converts a decimal amount to integer cents without float drift at
// the second decimal place.
func MinorUnits(amount float64) int64 {
	return int64(roundHalfAway(amount * 100))
}

func roundHalfAway(v float64) float64 {
	if v < 0 {
		return -roundHalfAway(-v)
	}
	return float64(int64(v + 0.5))
}
