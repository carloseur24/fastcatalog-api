package product

import (
	"errors"
	"math"
	"testing"
)

const (
	testFileID  = "1AbCdEfGhIjKlMnOpQrStUvWxYz012345"
	testFileID2 = "1ZzZzZzZzZzZzZzZzZzZzZzZzZz987654"
)

func adjustment(x, y, w, h float64) map[string]any {
	return map[string]any{
		"crop":    map[string]any{"x": x, "y": y, "w": w, "h": h},
		"filters": map[string]any{"brightness": 100.0, "contrast": 100.0, "saturation": 100.0},
	}
}

func TestNormalizeImageAdjustmentsKeepsAValidMap(t *testing.T) {
	input := map[string]any{
		testFileID: map[string]any{
			"crop":        map[string]any{"x": 0.1, "y": 0.2, "w": 0.5, "h": 0.6},
			"filters":     map[string]any{"brightness": 110.0, "contrast": 95.0, "saturation": 120.0},
			"hiResFileId": testFileID2,
		},
	}

	out, err := NormalizeImageAdjustments(input)
	if err != nil {
		t.Fatalf("NormalizeImageAdjustments: %v", err)
	}
	entry, ok := out[testFileID].(map[string]any)
	if !ok {
		t.Fatalf("entry = %#v", out[testFileID])
	}
	crop := entry["crop"].(map[string]any)
	if crop["x"] != 0.1 || crop["w"] != 0.5 {
		t.Errorf("crop = %+v", crop)
	}
	if entry["hiResFileId"] != testFileID2 {
		t.Errorf("hiResFileId = %v", entry["hiResFileId"])
	}
}

func TestNormalizeImageAdjustmentsClampsLikeTheStorefront(t *testing.T) {
	input := map[string]any{
		testFileID: map[string]any{
			"crop":    map[string]any{"x": -5.0, "y": 5.0, "w": 100.0, "h": 0.0},
			"filters": map[string]any{"brightness": 0.0, "contrast": 500.0, "saturation": -10.0},
		},
	}

	out, err := NormalizeImageAdjustments(input)
	if err != nil {
		t.Fatalf("NormalizeImageAdjustments: %v", err)
	}
	entry := out[testFileID].(map[string]any)
	crop := entry["crop"].(map[string]any)
	if crop["x"] != 0.0 || crop["y"] != 0.95 || crop["w"] != 1.0 || crop["h"] != MinCropSize {
		t.Errorf("crop = %+v, want {0 0.95 1 0.05}", crop)
	}
	filters := entry["filters"].(map[string]any)
	if filters["brightness"] != 50.0 || filters["contrast"] != 150.0 || filters["saturation"] != 0.0 {
		t.Errorf("filters = %+v", filters)
	}
}

func TestNormalizeImageAdjustmentsRejectsGarbage(t *testing.T) {
	cases := map[string]map[string]any{
		"invalid drive id": {"short": adjustment(0, 0, 1, 1)},
		"entry not object": {testFileID: "nope"},
		"missing crop":     {testFileID: map[string]any{"filters": map[string]any{}}},
		"crop not object":  {testFileID: map[string]any{"crop": "nope", "filters": map[string]any{}}},
		"missing x":        {testFileID: map[string]any{"crop": map[string]any{"y": 0.0, "w": 1.0, "h": 1.0}, "filters": map[string]any{"brightness": 100.0, "contrast": 100.0, "saturation": 100.0}}},
		"non-finite x":     {testFileID: map[string]any{"crop": map[string]any{"x": math.Inf(1), "y": 0.0, "w": 1.0, "h": 1.0}, "filters": map[string]any{"brightness": 100.0, "contrast": 100.0, "saturation": 100.0}}},
		"missing filters":  {testFileID: map[string]any{"crop": map[string]any{"x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0}}},
		"non-numeric saturation": {testFileID: map[string]any{
			"crop":    map[string]any{"x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0},
			"filters": map[string]any{"brightness": 100.0, "contrast": 100.0, "saturation": "high"},
		}},
	}

	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeImageAdjustments(input); err == nil {
				t.Fatal("want an error, got nil")
			} else if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestNormalizeImageAdjustmentsCapsTheMap(t *testing.T) {
	input := map[string]any{}
	for i := 0; i < MaxImageAdjustments; i++ {
		input[testFileID+string(rune('a'+i))] = adjustment(0, 0, 1, 1)
	}
	if _, err := NormalizeImageAdjustments(input); err != nil {
		t.Fatalf("20 entries must be accepted: %v", err)
	}

	input[testFileID+"extra"] = adjustment(0, 0, 1, 1)
	if _, err := NormalizeImageAdjustments(input); err == nil {
		t.Fatal("21 entries must be rejected")
	}
}

func TestNormalizeImageAdjustmentsDropsAnInvalidHiResPointer(t *testing.T) {
	input := map[string]any{
		testFileID: map[string]any{
			"crop":        map[string]any{"x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0},
			"filters":     map[string]any{"brightness": 100.0, "contrast": 100.0, "saturation": 100.0},
			"hiResFileId": "not a drive id",
		},
	}

	out, err := NormalizeImageAdjustments(input)
	if err != nil {
		t.Fatalf("NormalizeImageAdjustments: %v", err)
	}
	if _, ok := out[testFileID].(map[string]any)["hiResFileId"]; ok {
		t.Error("an invalid hiResFileId must be dropped, not stored")
	}
}

func TestNormalizeImageAdjustmentsKeepsAnEmptyMap(t *testing.T) {
	out, err := NormalizeImageAdjustments(map[string]any{})
	if err != nil {
		t.Fatalf("NormalizeImageAdjustments: %v", err)
	}
	if out == nil || len(out) != 0 {
		t.Fatalf("out = %#v, want an empty non-nil map (clear operation)", out)
	}
}
