package workers

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/gen2brain/webp"
)

func sampleImage(t *testing.T, width, height int, withAlpha bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			alpha := uint8(255)
			if withAlpha && x < width/2 {
				alpha = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 255), G: uint8(y % 255), B: 120, A: alpha})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRenderWebPAndHeroResizeWithoutEnlarging(t *testing.T) {
	source := sampleImage(t, 1200, 600, true)

	rendered, err := renderWebP(source, 400)
	if err != nil {
		t.Fatalf("renderWebP: %v", err)
	}
	decoded, err := webp.Decode(bytes.NewReader(rendered))
	if err != nil {
		t.Fatalf("decode rendered webp: %v", err)
	}
	if decoded.Bounds().Dx() != 400 || decoded.Bounds().Dy() != 200 {
		t.Fatalf("webp bounds = %v, want 400x200", decoded.Bounds())
	}

	small, err := renderWebP(sampleImage(t, 120, 80, false), 400)
	if err != nil {
		t.Fatalf("renderWebP small: %v", err)
	}
	decodedSmall, err := webp.Decode(bytes.NewReader(small))
	if err != nil {
		t.Fatalf("decode small webp: %v", err)
	}
	if decodedSmall.Bounds().Dx() != 120 || decodedSmall.Bounds().Dy() != 80 {
		t.Fatalf("small bounds = %v, want 120x80 (no enlargement)", decodedSmall.Bounds())
	}

	hero, err := renderMetaHero(sampleImage(t, 1600, 800, true))
	if err != nil {
		t.Fatalf("renderMetaHero: %v", err)
	}
	heroConfig, err := jpeg.DecodeConfig(bytes.NewReader(hero))
	if err != nil {
		t.Fatalf("decode hero config: %v", err)
	}
	if heroConfig.Width != 800 || heroConfig.Height != 400 {
		t.Fatalf("hero config = %dx%d, want 800x400", heroConfig.Width, heroConfig.Height)
	}
	heroImg, err := jpeg.Decode(bytes.NewReader(hero))
	if err != nil {
		t.Fatalf("decode hero: %v", err)
	}
	r, g, b, _ := heroImg.At(1, 1).RGBA()
	if r>>8 < 200 || g>>8 < 200 || b>>8 < 200 {
		t.Fatalf("flattened alpha is not white: r=%d g=%d b=%d", r>>8, g>>8, b>>8)
	}
}

func TestRenderMetaHeroFromWebPAndHeicDetection(t *testing.T) {
	source := sampleImage(t, 200, 100, false)
	var webpBuf bytes.Buffer
	img, err := png.Decode(bytes.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := webp.Encode(&webpBuf, img, webp.Options{Quality: 70}); err != nil {
		t.Fatal(err)
	}
	hero, err := renderMetaHero(webpBuf.Bytes())
	if err != nil {
		t.Fatalf("renderMetaHero webp: %v", err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(hero))
	if err != nil || cfg.Width != 200 || cfg.Height != 100 {
		t.Fatalf("hero cfg = %+v, err=%v", cfg, err)
	}
	if !isHeicLike("photo.HEIC", "application/octet-stream") ||
		!isHeicLike("photo.bin", "image/heif") ||
		isHeicLike("photo.jpg", "image/jpeg") {
		t.Fatal("isHeicLike mismatch")
	}
}
