package workers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/carloseur24/fastcatalog-api/internal/jobs"
)

type imagesOptimizePayload struct {
	Apply             *bool  `json:"apply"`
	Refresh           bool   `json:"refresh"`
	PruneOrphans      *bool  `json:"prune_orphans"`
	PruneOrphansCamel *bool  `json:"pruneOrphans"`
	Limit             *int   `json:"limit"`
	Manifest          string `json:"manifest"`
}

type optimizeResult struct {
	Skipped          bool   `json:"skipped"`
	Mode             string `json:"mode"`
	CatalogOriginals int    `json:"catalog_originals"`
	ThisRun          int    `json:"this_run"`
	ToProcess        int    `json:"to_process"`
	OlderEdits       int    `json:"older_edits"`
	Orphans          int    `json:"orphans"`
	Created          int    `json:"created"`
	Updated          int    `json:"updated"`
	Pruned           int    `json:"pruned"`
	Failed           int    `json:"failed"`
	Manifest         string `json:"manifest"`
}

func parseImagesOptimizePayload(raw json.RawMessage) (apply, refresh, pruneOrphans bool, limit int, manifestOverride string, err error) {
	apply = true
	limit = -1
	if len(strings.TrimSpace(string(raw))) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	var payload imagesOptimizePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, false, false, 0, "", fmt.Errorf("decode images.optimize payload: %w", err)
	}
	if payload.Apply != nil {
		apply = *payload.Apply
	}
	refresh = payload.Refresh
	if payload.PruneOrphans != nil && *payload.PruneOrphans {
		pruneOrphans = true
	}
	if payload.PruneOrphansCamel != nil && *payload.PruneOrphansCamel {
		pruneOrphans = true
	}
	if payload.Limit != nil {
		if *payload.Limit <= 0 {
			return false, false, false, 0, "", errors.New("images.optimize: limit must be a positive integer")
		}
		limit = *payload.Limit
	}
	return apply, refresh, pruneOrphans, limit, strings.TrimSpace(payload.Manifest), nil
}

func (w *Worker) driveClientFor(ctx context.Context, apply bool) (*http.Client, error) {
	oauth := w.oauthFromEnv()
	serviceAccount := w.serviceAccountFromEnv()
	if apply {
		if oauth == nil {
			return nil, errors.New("images.optimize --apply needs OAuth as the catalog owner (GOOGLE_OAUTH_*)")
		}
		client, _ := w.oauthClient(ctx, oauth, driveWriteScope)
		return client, nil
	}
	if oauth != nil {
		client, _ := w.oauthClient(ctx, oauth, driveReadScope)
		return client, nil
	}
	if serviceAccount != nil {
		return w.serviceAccountClient(ctx, serviceAccount, driveReadScope)
	}
	return nil, errors.New("images.optimize: no Google credentials configured")
}

func (w *Worker) loadSource(ctx context.Context, client *http.Client, orig original) ([]byte, error) {
	if isHeicLike(orig.Name, orig.Mime) {
		return w.fetchGoogleImage(ctx, client, orig.ID, 1600, "webp")
	}
	return w.downloadFile(ctx, client, orig.ID)
}

func (w *Worker) uploadOrAdopt(ctx context.Context, client *http.Client, folderID, name, mimeType string, body []byte) (string, error) {
	id, err := w.uploadFile(ctx, client, name, folderID, mimeType, body)
	if err == nil {
		return id, nil
	}
	children, listErr := w.listChildren(ctx, client, folderID)
	if listErr != nil {
		return "", err
	}
	var matches []driveFile
	for _, child := range children {
		if child.Name == name {
			matches = append(matches, child)
		}
	}
	if len(matches) == 1 {
		w.logger().Warn("adopted existing rendition after upload error", "name", name, "id", matches[0].ID)
		return matches[0].ID, nil
	}
	return "", err
}

func setWidthID(row *manifestRow, width int, id string) {
	switch width {
	case 200:
		row.W200 = id
	case 400:
		row.W400 = id
	case 800:
		row.W800 = id
	}
}

type catalogProduct struct {
	SKU    string   `json:"sku"`
	Images []string `json:"images"`
	Media  []struct {
		DriveFileID string `json:"driveFileId"`
	} `json:"media"`
}

func (w *Worker) loadSKUsByOriginal(ctx context.Context) (map[string][]string, error) {
	base := w.getenv("FC_API_URL")
	if base == "" {
		base = w.catalogBase
	}
	base = strings.TrimRight(base, "/")
	out := make(map[string][]string)
	cursor := ""
	for page := 0; page < 1000; page++ {
		query := url.Values{}
		query.Set("limit", "100")
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		payload, err := w.request(ctx, w.httpClient, http.MethodGet, base+"/v1/public/catalog?"+query.Encode(), nil, nil)
		if err != nil {
			return nil, err
		}
		var response struct {
			Items      []catalogProduct `json:"items"`
			NextCursor string           `json:"next_cursor"`
		}
		if err := json.Unmarshal(payload, &response); err != nil {
			return nil, fmt.Errorf("decode catalog: %w", err)
		}
		for _, product := range response.Items {
			sku := strings.TrimSpace(product.SKU)
			if sku == "" {
				continue
			}
			ids := make(map[string]bool)
			for _, id := range product.Images {
				if id != "" {
					ids[id] = true
				}
			}
			for _, media := range product.Media {
				if media.DriveFileID != "" {
					ids[media.DriveFileID] = true
				}
			}
			for id := range ids {
				list := out[id]
				found := false
				for _, existing := range list {
					if existing == sku {
						found = true
						break
					}
				}
				if !found {
					out[id] = append(list, sku)
				}
			}
		}
		next := response.NextCursor
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	return out, nil
}

// ImagesOptimize walks the Drive catalog and generates missing (or, with
// refresh, stale) WebP renditions plus the JPEG metadata hero, manifesting the
// result exactly like the former Node worker.
func (w *Worker) ImagesOptimize(ctx context.Context, job jobs.Job) (any, error) {
	apply, refresh, pruneOrphans, limit, manifestOverride, err := parseImagesOptimizePayload(job.Payload)
	if err != nil {
		return nil, err
	}
	manifestPath := manifestOverride
	if manifestPath == "" {
		manifestPath = w.envOr("IMAGE_OPTIMIZATION_MANIFEST", "docs/image-optimization.csv")
	}
	manifestPath, err = filepath.Abs(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("resolve manifest path: %w", err)
	}
	mode := "dry_run"
	if apply {
		mode = "apply"
	}

	client, err := w.driveClientFor(ctx, apply)
	if err != nil {
		return nil, err
	}
	rootID := w.getenv("GOOGLE_DRIVE_CATALOG_FOLDER_ID")
	if rootID == "" {
		return nil, errors.New("images.optimize: GOOGLE_DRIVE_CATALOG_FOLDER_ID is required")
	}

	images, err := w.walkImages(ctx, client, rootID, map[string]bool{optimizedFolder: true})
	if err != nil {
		return nil, err
	}
	originals := make([]original, 0, len(images))
	for _, img := range images {
		originals = append(originals, original{
			ID:           img.ID,
			Name:         img.Name,
			Folder:       img.Folder,
			Size:         img.Size,
			Mime:         img.MimeType,
			ModifiedTime: img.ModifiedTime,
		})
	}
	scoped := originals
	if limit > 0 && limit < len(scoped) {
		scoped = scoped[:limit]
	}

	optimizedID, err := w.findChildFolder(ctx, client, rootID, optimizedFolder)
	if err != nil {
		return nil, err
	}
	var existingFiles []driveFile
	if optimizedID != "" {
		existingFiles, err = w.listChildren(ctx, client, optimizedID)
		if err != nil {
			return nil, err
		}
	}
	existingEntries := make([]renditionExisting, 0, len(existingFiles))
	type existingRef struct {
		id   string
		size int64
	}
	byName := make(map[string]existingRef, len(existingFiles))
	for _, file := range existingFiles {
		existingEntries = append(existingEntries, renditionExisting{
			ID:           file.ID,
			Name:         file.Name,
			ModifiedTime: file.ModifiedTime,
		})
		byName[file.Name] = existingRef{id: file.ID, size: file.sizeInt()}
	}
	state := indexRenditionState(existingEntries)
	tasks := staleRenditions(scoped, state, refresh)

	olderEdits := 0
	for _, task := range staleRenditions(scoped, state, true) {
		for _, edit := range task.widths {
			if edit.existing != nil {
				olderEdits++
			}
		}
		if task.hero != nil && task.hero.existing != nil {
			olderEdits++
		}
	}

	var targetNames []string
	for _, task := range tasks {
		for _, edit := range task.widths {
			if edit.existing == nil {
				targetNames = append(targetNames, renditionFileName(task.original.ID, edit.width))
			}
		}
		if task.hero != nil && task.hero.existing == nil {
			targetNames = append(targetNames, metaHeroFileName(task.original.ID))
		}
	}
	if dupes := duplicateTargets(targetNames); len(dupes) > 0 {
		return nil, fmt.Errorf("images.optimize: refusing to create %d duplicate rendition name(s): %s", len(dupes), strings.Join(dupes, ", "))
	}

	presentIDs := make(map[string]bool, len(originals))
	for _, orig := range originals {
		presentIDs[orig.ID] = true
	}
	orphans := orphanRenditions(existingEntries, presentIDs)
	hasOrphanWork := apply && pruneOrphans && len(orphans) > 0

	if len(tasks) == 0 && !hasOrphanWork {
		w.logger().Info("images.optimize skipped; every rendition is current",
			"catalog_originals", len(originals), "this_run", len(scoped), "older_edits", olderEdits, "orphans", len(orphans))
		return optimizeResult{
			Skipped:          true,
			Mode:             mode,
			CatalogOriginals: len(originals),
			ThisRun:          len(scoped),
			OlderEdits:       olderEdits,
			Orphans:          len(orphans),
			Manifest:         manifestPath,
		}, nil
	}

	skusByOriginal, skuErr := w.loadSKUsByOriginal(ctx)
	if skuErr != nil {
		w.logger().Warn("catalog API unavailable; manifest SKUs will be blank", "error", skuErr)
		skusByOriginal = map[string][]string{}
	}

	result := optimizeResult{
		Mode:             mode,
		CatalogOriginals: len(originals),
		ThisRun:          len(scoped),
		ToProcess:        len(tasks),
		OlderEdits:       olderEdits,
		Orphans:          len(orphans),
		Manifest:         manifestPath,
	}

	uploadFolderID := optimizedID
	if apply && len(targetNames) > 0 && uploadFolderID == "" {
		uploadFolderID, err = w.ensureFolder(ctx, client, rootID, optimizedFolder)
		if err != nil {
			return nil, err
		}
	}

	populateExisting := func(row *manifestRow, originalID string) {
		for _, width := range renditionWidths {
			if existing, ok := byName[renditionFileName(originalID, width)]; ok {
				setWidthID(row, width, existing.id)
				if width == 400 {
					row.W400Bytes = existing.size
				}
			}
		}
		if hero, ok := byName[metaHeroFileName(originalID)]; ok {
			row.HeroJPG = hero.id
		}
	}

	var freshRows []manifestRow
	for _, task := range tasks {
		row := emptyManifestRow(task.original)
		row.SKUs = strings.Join(skusByOriginal[task.original.ID], "|")
		populateExisting(&row, task.original.ID)
		if !apply {
			freshRows = append(freshRows, row)
			continue
		}
		originalBytes, err := w.loadSource(ctx, client, task.original)
		if err != nil {
			result.Failed++
			w.logger().Error("images.optimize original failed", "name", task.original.Name, "id", task.original.ID, "error", err)
			continue
		}
		taskFailed := false
		for _, edit := range task.widths {
			bytes, err := renderWebP(originalBytes, edit.width)
			if err != nil {
				result.Failed++
				taskFailed = true
				w.logger().Error("images.optimize render failed", "name", task.original.Name, "id", task.original.ID, "width", edit.width, "error", err)
				break
			}
			var id string
			if edit.existing != nil {
				id, err = w.updateFile(ctx, client, edit.existing.ID, "image/webp", bytes)
			} else {
				id, err = w.uploadOrAdopt(ctx, client, uploadFolderID, renditionFileName(task.original.ID, edit.width), "image/webp", bytes)
			}
			if err != nil {
				result.Failed++
				taskFailed = true
				w.logger().Error("images.optimize upload failed", "name", task.original.Name, "id", task.original.ID, "width", edit.width, "error", err)
				break
			}
			setWidthID(&row, edit.width, id)
			if edit.width == 400 {
				row.W400Bytes = int64(len(bytes))
			}
			if edit.existing != nil {
				result.Updated++
			} else {
				result.Created++
			}
		}
		if taskFailed {
			continue
		}
		if task.hero != nil {
			bytes, err := renderMetaHero(originalBytes)
			if err != nil {
				result.Failed++
				w.logger().Error("images.optimize hero render failed", "name", task.original.Name, "id", task.original.ID, "error", err)
				continue
			}
			var id string
			if task.hero.existing != nil {
				id, err = w.updateFile(ctx, client, task.hero.existing.ID, "image/jpeg", bytes)
			} else {
				id, err = w.uploadOrAdopt(ctx, client, uploadFolderID, metaHeroFileName(task.original.ID), "image/jpeg", bytes)
			}
			if err != nil {
				result.Failed++
				w.logger().Error("images.optimize hero upload failed", "name", task.original.Name, "id", task.original.ID, "error", err)
				continue
			}
			row.HeroJPG = id
			if task.hero.existing != nil {
				result.Updated++
			} else {
				result.Created++
			}
		}
		freshRows = append(freshRows, row)
	}

	taskByID := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		taskByID[task.original.ID] = true
	}
	for _, orig := range scoped {
		if taskByID[orig.ID] {
			continue
		}
		row := emptyManifestRow(orig)
		row.SKUs = strings.Join(skusByOriginal[orig.ID], "|")
		populateExisting(&row, orig.ID)
		freshRows = append(freshRows, row)
	}

	if apply {
		after, listErr := w.listChildren(ctx, client, optimizedID)
		if listErr == nil {
			names := make([]string, 0, len(after))
			for _, file := range after {
				names = append(names, file.Name)
			}
			if dupes := duplicateTargets(names); len(dupes) > 0 {
				w.logger().Warn("duplicate rendition filenames in "+optimizedFolder, "count", len(dupes), "example", dupes[0])
			}
		}
	}

	if len(orphans) > 0 {
		if apply && pruneOrphans {
			for _, orphan := range orphans {
				if err := w.deleteFile(ctx, client, orphan.ID); err != nil {
					result.Failed++
					w.logger().Error("images.optimize prune failed", "name", orphan.Name, "id", orphan.ID, "error", err)
				} else {
					result.Pruned++
				}
			}
		} else {
			w.logger().Warn("orphan renditions reported, not deleted", "count", len(orphans), "example", orphans[0].Name)
		}
	}

	existingManifest, err := readManifestIfExists(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	merged := mergeManifest(existingManifest, freshRows)
	if err := writeManifestAtomic(manifestPath, merged); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}

	if result.Failed > 0 {
		return result, fmt.Errorf("images.optimize: %d failure(s)", result.Failed)
	}
	return result, nil
}

var _ jobs.Handler = (*Worker)(nil).ImagesOptimize
