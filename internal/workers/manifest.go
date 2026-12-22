package workers

import (
	"encoding/csv"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type manifestRow struct {
	OriginalID       string
	OriginalName     string
	OriginalModified string
	SKUs             string
	W200             string
	W400             string
	W800             string
	HeroJPG          string
	OriginalBytes    int64
	W400Bytes        int64
	Status           string
}

func emptyManifestRow(orig original) manifestRow {
	return manifestRow{
		OriginalID:       orig.ID,
		OriginalName:     orig.Name,
		OriginalModified: orig.ModifiedTime,
		OriginalBytes:    orig.Size,
		Status:           "SKIP",
	}
}

func csvField(value string) string {
	if strings.ContainsAny(value, ",\"\r\n") {
		return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
	}
	return value
}

func buildManifest(rows []manifestRow) string {
	var b strings.Builder
	b.WriteString(manifestHeaderLine)
	b.WriteByte('\n')
	for _, row := range rows {
		status := row.Status
		if status == "" {
			status = "SKIP"
		}
		fields := []string{
			csvField(row.OriginalID),
			csvField(row.OriginalName),
			csvField(row.OriginalModified),
			csvField(row.SKUs),
			csvField(row.W200),
			csvField(row.W400),
			csvField(row.W800),
			csvField(row.HeroJPG),
			strconv.FormatInt(row.OriginalBytes, 10),
			strconv.FormatInt(row.W400Bytes, 10),
			csvField(status),
		}
		b.WriteString(strings.Join(fields, ","))
		b.WriteByte('\n')
	}
	return b.String()
}

func parseManifest(text string) ([]manifestRow, error) {
	reader := csv.NewReader(strings.NewReader(text))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	index := make(map[string]int)
	for i, header := range records[0] {
		index[strings.ToLower(strings.TrimSpace(header))] = i
	}
	cell := func(cols []string, name string) string {
		i, ok := index[name]
		if !ok || i >= len(cols) {
			return ""
		}
		return strings.TrimSpace(cols[i])
	}
	rows := make([]manifestRow, 0, len(records)-1)
	for _, cols := range records[1:] {
		status := strings.ToUpper(cell(cols, "status"))
		if status != "APPROVE" {
			status = "SKIP"
		}
		originalBytes, _ := strconv.ParseInt(cell(cols, "original_bytes"), 10, 64)
		w400Bytes, _ := strconv.ParseInt(cell(cols, "w400_bytes"), 10, 64)
		rows = append(rows, manifestRow{
			OriginalID:       cell(cols, "original_id"),
			OriginalName:     cell(cols, "original_name"),
			OriginalModified: cell(cols, "original_modified"),
			SKUs:             cell(cols, "skus"),
			W200:             cell(cols, "w200_id"),
			W400:             cell(cols, "w400_id"),
			W800:             cell(cols, "w800_id"),
			HeroJPG:          cell(cols, "hero_jpg_id"),
			OriginalBytes:    originalBytes,
			W400Bytes:        w400Bytes,
			Status:           status,
		})
	}
	return rows, nil
}

func mergeManifest(existing, fresh []manifestRow) []manifestRow {
	byID := make(map[string]manifestRow, len(existing))
	for _, row := range existing {
		byID[row.OriginalID] = row
	}
	out := make([]manifestRow, 0, len(fresh)+len(existing))
	seen := make(map[string]bool, len(fresh))
	for _, row := range fresh {
		seen[row.OriginalID] = true
		prev, hasPrev := byID[row.OriginalID]
		if !hasPrev {
			out = append(out, row)
			continue
		}
		if row.OriginalModified == "" {
			row.OriginalModified = prev.OriginalModified
		}
		if row.W200 == "" {
			row.W200 = prev.W200
		}
		if row.W400 == "" {
			row.W400 = prev.W400
		}
		if row.W800 == "" {
			row.W800 = prev.W800
		}
		if row.HeroJPG == "" {
			row.HeroJPG = prev.HeroJPG
		}
		row.Status = prev.Status
		out = append(out, row)
	}
	for _, row := range existing {
		if !seen[row.OriginalID] {
			out = append(out, row)
		}
	}
	return out
}

func writeManifestAtomic(path string, rows []manifestRow) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(directory, ".image-optimization-*.csv")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.WriteString(buildManifest(rows)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil { //nolint:gosec // review manifest is read by operators and spreadsheets.
		return err
	}
	return os.Rename(tmpName, path)
}

func readManifestIfExists(path string) ([]manifestRow, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // operator-configured manifest path.
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseManifest(string(raw))
}
