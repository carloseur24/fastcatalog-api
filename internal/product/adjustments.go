package product

import (
	"math"
	"regexp"
)

// Per-image crop/filter metadata mirrors the storefront model
// (`src/lib/image-adjustments.ts`). The API stores the exact same JSONB shape
// the Firestore product document uses, so a migrated catalog renders without a
// second contract:
//
//	{"<driveFileId>": {"crop": {"x","y","w","h"}, "filters": {"brightness","contrast","saturation"},
//	                   "hiResFileId"?: "..."}}
//
// Coordinates are normalized to the upright source image. A crop edge never
// goes below 5% and never leaves [0,1]; filters clamp to their storefront
// ranges. Malformed entries are rejected here (the storefront already dropped
// malformed entries on read, but an API write must not store garbage).
const (
	MaxImageAdjustments = 20
	MinCropSize         = 0.05
)

var driveFileIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{10,50}$`)

// IsDriveFileID reports whether value has the shape the storefront accepts for
// a Drive file id.
func IsDriveFileID(value string) bool {
	return driveFileIDPattern.MatchString(value)
}

// NormalizeImageAdjustments validates and clamps a per-image adjustment map.
//
// A nil map is "unchanged" at the caller; an empty but non-nil map clears the
// field. Keys must be plausible Drive file ids and each entry must carry a full
// crop and filter triple, matching the storefront sanitizer.
func NormalizeImageAdjustments(input map[string]any) (map[string]any, error) {
	if len(input) > MaxImageAdjustments {
		return nil, invalid("image_adjustments supports at most %d entries", MaxImageAdjustments)
	}

	out := make(map[string]any, len(input))
	for fileID, raw := range input {
		if !IsDriveFileID(fileID) {
			return nil, invalid("image_adjustments key %q is not a valid Drive file id", fileID)
		}
		entry, ok := raw.(map[string]any)
		if !ok {
			return nil, invalid("image_adjustments[%q] must be an object", fileID)
		}
		adjustment, err := normalizeAdjustment(entry)
		if err != nil {
			return nil, err
		}
		out[fileID] = adjustment
	}
	return out, nil
}

func normalizeAdjustment(entry map[string]any) (map[string]any, error) {
	cropRaw, ok := entry["crop"].(map[string]any)
	if !ok {
		return nil, invalid("image adjustment crop must be an object")
	}
	x, ok := finiteNumber(cropRaw["x"])
	if !ok {
		return nil, invalid("image adjustment crop.x must be a finite number")
	}
	y, ok := finiteNumber(cropRaw["y"])
	if !ok {
		return nil, invalid("image adjustment crop.y must be a finite number")
	}
	w, ok := finiteNumber(cropRaw["w"])
	if !ok {
		return nil, invalid("image adjustment crop.w must be a finite number")
	}
	h, ok := finiteNumber(cropRaw["h"])
	if !ok {
		return nil, invalid("image adjustment crop.h must be a finite number")
	}
	x, w = clampAxis(x, w)
	y, h = clampAxis(y, h)

	filtersRaw, ok := entry["filters"].(map[string]any)
	if !ok {
		return nil, invalid("image adjustment filters must be an object")
	}
	brightness, ok := finiteNumber(filtersRaw["brightness"])
	if !ok {
		return nil, invalid("image adjustment filters.brightness must be a finite number")
	}
	contrast, ok := finiteNumber(filtersRaw["contrast"])
	if !ok {
		return nil, invalid("image adjustment filters.contrast must be a finite number")
	}
	saturation, ok := finiteNumber(filtersRaw["saturation"])
	if !ok {
		return nil, invalid("image adjustment filters.saturation must be a finite number")
	}

	adjustment := map[string]any{
		"crop": map[string]any{"x": x, "y": y, "w": w, "h": h},
		"filters": map[string]any{
			"brightness": clamp(brightness, 50, 150),
			"contrast":   clamp(contrast, 50, 150),
			"saturation": clamp(saturation, 0, 200),
		},
	}
	if hiRes, ok := entry["hiResFileId"].(string); ok && IsDriveFileID(hiRes) {
		adjustment["hiResFileId"] = hiRes
	}
	return adjustment, nil
}

// clampAxis clamps the size first, then pulls the start back so start+size
// never leaves the source image (same order as the storefront sanitizer).
func clampAxis(start, size float64) (float64, float64) {
	clampedSize := clamp(size, MinCropSize, 1)
	return clamp(start, 0, 1-clampedSize), clampedSize
}

func clamp(value, lo, hi float64) float64 {
	if value < lo {
		return lo
	}
	if value > hi {
		return hi
	}
	return value
}

func finiteNumber(value any) (float64, bool) {
	number, ok := value.(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}
