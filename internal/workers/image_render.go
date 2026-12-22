package workers

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"

	"github.com/disintegration/imaging"
	"github.com/gen2brain/webp"
)

func isHeicLike(name, mimeType string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".heic") || strings.HasSuffix(lower, ".heif") {
		return true
	}
	return mimeType == "image/heic" || mimeType == "image/heif"
}

func decodeImage(data []byte) (image.Image, error) {
	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err == nil {
		return img, nil
	}
	webpImg, webpErr := webp.Decode(bytes.NewReader(data), webp.Options{AutoRotate: true})
	if webpErr == nil {
		return webpImg, nil
	}
	return nil, fmt.Errorf("decode image: %w (webp: %w)", err, webpErr)
}

func resizeToWidth(img image.Image, width int) image.Image {
	if width > 0 && img.Bounds().Dx() > width {
		return imaging.Resize(img, width, 0, imaging.Lanczos)
	}
	return img
}

func renderWebP(data []byte, width int) ([]byte, error) {
	img, err := decodeImage(data)
	if err != nil {
		return nil, err
	}
	resized := resizeToWidth(img, width)
	var buf bytes.Buffer
	if err := webp.Encode(&buf, resized, webp.Options{Quality: renditionQuality, Method: 4}); err != nil {
		return nil, fmt.Errorf("encode webp: %w", err)
	}
	return buf.Bytes(), nil
}

func renderMetaHero(data []byte) ([]byte, error) {
	img, err := decodeImage(data)
	if err != nil {
		return nil, err
	}
	resized := resizeToWidth(img, metaHeroWidth)
	bounds := resized.Bounds()
	flattened := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(flattened, flattened.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flattened, flattened.Bounds(), resized, bounds.Min, draw.Over)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, flattened, &jpeg.Options{Quality: metaHeroQuality}); err != nil {
		return nil, fmt.Errorf("encode jpeg: %w", err)
	}
	return buf.Bytes(), nil
}
