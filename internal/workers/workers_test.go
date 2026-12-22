package workers

import (
	"testing"
	"time"
)

func TestRenditionStateStaleAndOrphanDecisions(t *testing.T) {
	orig := original{ID: "orig1234567890", Name: "photo.jpg", ModifiedTime: "2026-02-01T00:00:00Z"}
	entries := []renditionExisting{
		{ID: "w200id", Name: "orig1234567890-w200.webp", ModifiedTime: "2026-01-01T00:00:00Z"},
		{ID: "w400id", Name: "orig1234567890-w400.webp", ModifiedTime: "2026-03-01T00:00:00Z"},
		{ID: "orphanid", Name: "orphan1234567890-w200.webp", ModifiedTime: "2026-01-01T00:00:00Z"},
		{ID: "unrelated", Name: "notes.txt", ModifiedTime: "2026-01-01T00:00:00Z"},
	}
	state := indexRenditionState(entries)

	tasks := staleRenditions([]original{orig}, state, false)
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want 1", len(tasks))
	}
	if len(tasks[0].widths) != 1 || tasks[0].widths[0].width != 800 || tasks[0].widths[0].existing != nil {
		t.Fatalf("default task widths = %+v, want only missing w800", tasks[0].widths)
	}
	if tasks[0].hero == nil || tasks[0].hero.existing != nil {
		t.Fatalf("default task hero = %+v, want missing", tasks[0].hero)
	}

	refreshed := staleRenditions([]original{orig}, state, true)
	if len(refreshed) != 1 {
		t.Fatalf("refresh tasks = %d, want 1", len(refreshed))
	}
	if len(refreshed[0].widths) != 2 {
		t.Fatalf("refresh widths = %+v, want stale w200 + missing w800", refreshed[0].widths)
	}
	if refreshed[0].widths[0].width != 200 || refreshed[0].widths[0].existing == nil || refreshed[0].widths[0].existing.ID != "w200id" {
		t.Fatalf("refresh stale width = %+v", refreshed[0].widths[0])
	}

	orphans := orphanRenditions(entries, map[string]bool{orig.ID: true})
	if len(orphans) != 1 || orphans[0].ID != "orphanid" {
		t.Fatalf("orphans = %+v, want orphanid only", orphans)
	}

	if got := duplicateTargets([]string{"a", "b", "a"}); len(got) != 1 || got[0] != "a" {
		t.Fatalf("duplicateTargets = %v", got)
	}
	if originalIDFromRenditionFile("orig1234567890-hero.jpg") != "orig1234567890" {
		t.Fatal("hero filename did not map to original id")
	}
	if originalIDFromRenditionFile("notes.txt") != "" {
		t.Fatal("unrelated file mapped to an original id")
	}
}

func TestManifestRoundTripAndMergePreservesHumanState(t *testing.T) {
	rows := []manifestRow{
		{
			OriginalID:       "orig1234567890",
			OriginalName:     `Control "TV", 32"`,
			OriginalModified: "2026-01-01T00:00:00Z",
			SKUs:             "SKU-1|SKU-2",
			W200:             "w200",
			W400:             "w400",
			W800:             "w800",
			HeroJPG:          "hero",
			OriginalBytes:    2048,
			W400Bytes:        640,
			Status:           "APPROVE",
		},
	}
	rendered := buildManifest(rows)
	parsed, err := parseManifest(rendered)
	if err != nil {
		t.Fatalf("parseManifest: %v", err)
	}
	if len(parsed) != 1 || parsed[0].OriginalName != rows[0].OriginalName || parsed[0].Status != "APPROVE" {
		t.Fatalf("parsed = %+v", parsed)
	}

	fresh := []manifestRow{{
		OriginalID:       rows[0].OriginalID,
		OriginalName:     rows[0].OriginalName,
		OriginalModified: rows[0].OriginalModified,
		OriginalBytes:    rows[0].OriginalBytes,
		Status:           "SKIP",
	}}
	merged := mergeManifest(parsed, fresh)
	if len(merged) != 1 || merged[0].Status != "APPROVE" || merged[0].W200 != "w200" || merged[0].HeroJPG != "hero" {
		t.Fatalf("merged = %+v", merged)
	}

	regenerated := []manifestRow{{
		OriginalID:       rows[0].OriginalID,
		OriginalName:     rows[0].OriginalName,
		OriginalModified: rows[0].OriginalModified,
		W200:             "neww200",
		Status:           "SKIP",
	}}
	merged = mergeManifest(parsed, regenerated)
	if merged[0].W200 != "neww200" || merged[0].W400 != "w400" || merged[0].Status != "APPROVE" {
		t.Fatalf("regenerated merge = %+v", merged)
	}

	oldOnly := []manifestRow{{OriginalID: "old1234567890", OriginalName: "old.jpg", Status: "SKIP"}}
	merged = mergeManifest(parsed, append(fresh, oldOnly...))
	if len(merged) != 2 {
		t.Fatalf("merged length = %d, want old manifest row kept", len(merged))
	}
}

func TestPredatesHandlesUnparseableTimestamps(t *testing.T) {
	if predates("bad", "2026-01-01T00:00:00Z") {
		t.Fatal("unparseable rendition time treated as stale")
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if !predates(base.Add(-time.Hour).Format(time.RFC3339), base.Format(time.RFC3339)) {
		t.Fatal("older rendition not treated as stale")
	}
	if predates(base.Add(time.Hour).Format(time.RFC3339), base.Format(time.RFC3339)) {
		t.Fatal("newer rendition treated as stale")
	}
}
