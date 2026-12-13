package httpapi

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	_ "image/gif"
)

const (
	maxLogoUploadBytes = 10 << 20
	maxLogoStoredBytes = 256 << 10
	maxLogoDimension   = 512
	maxLogoPixels      = 16_000_000
)

var (
	errLogoTooLarge      = errors.New("logo remains too large after compression")
	errLogoTooManyPixels = errors.New("logo exceeds the pixel limit")
)

// normalizeLogo decodes an uploaded image, scales it down and re-encodes it
// with the smallest sensible format. Transparency is preserved as PNG.
func normalizeLogo(raw []byte) ([]byte, string, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	if int64(config.Width)*int64(config.Height) > maxLogoPixels {
		return nil, "", errLogoTooManyPixels
	}
	source, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	for _, dimension := range []int{maxLogoDimension, 384, 256, 128} {
		scaled := scaleImage(source, dimension)
		data, mimeType, err := encodeLogo(scaled)
		if err != nil {
			return nil, "", err
		}
		if len(data) <= maxLogoStoredBytes {
			return data, mimeType, nil
		}
	}
	return nil, "", errLogoTooLarge
}

func scaleImage(source image.Image, maximum int) image.Image {
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= maximum && height <= maximum {
		return source
	}
	scale := float64(maximum) / float64(width)
	if height > width {
		scale = float64(maximum) / float64(height)
	}
	newWidth := max(1, int(float64(width)*scale+0.5))
	newHeight := max(1, int(float64(height)*scale+0.5))
	target := image.NewNRGBA(image.Rect(0, 0, newWidth, newHeight))
	draw.CatmullRom.Scale(target, target.Bounds(), source, bounds, draw.Over, nil)
	return target
}

func encodeLogo(source image.Image) ([]byte, string, error) {
	var pngBuffer bytes.Buffer
	pngEncoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := pngEncoder.Encode(&pngBuffer, source); err != nil {
		return nil, "", err
	}
	if hasTransparency(source) {
		return pngBuffer.Bytes(), "image/png", nil
	}
	var jpegBuffer bytes.Buffer
	if err := jpeg.Encode(&jpegBuffer, source, &jpeg.Options{Quality: 88}); err != nil {
		return nil, "", err
	}
	if jpegBuffer.Len() < pngBuffer.Len() {
		return jpegBuffer.Bytes(), "image/jpeg", nil
	}
	return pngBuffer.Bytes(), "image/png", nil
}

func hasTransparency(source image.Image) bool {
	bounds := source.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			_, _, _, alpha := color.NRGBAModel.Convert(source.At(x, y)).RGBA()
			if alpha < 0xffff {
				return true
			}
		}
	}
	return false
}
