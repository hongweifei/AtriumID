package httpapi

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestNormalizeLogoScalesAndCompresses(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 1600, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 1600; x++ {
			source.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 255), G: uint8(y % 255), B: 120, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	normalized, mimeType, err := normalizeLogo(encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(normalized) > maxLogoStoredBytes {
		t.Fatalf("normalized logo is %d bytes", len(normalized))
	}
	if mimeType != "image/png" && mimeType != "image/jpeg" {
		t.Fatalf("mime = %q", mimeType)
	}
	imageValue, _, err := image.Decode(bytes.NewReader(normalized))
	if err != nil {
		t.Fatal(err)
	}
	bounds := imageValue.Bounds()
	if bounds.Dx() > maxLogoDimension || bounds.Dy() > maxLogoDimension {
		t.Fatalf("dimensions = %dx%d", bounds.Dx(), bounds.Dy())
	}
}

func TestNormalizeLogoPreservesTransparency(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			source.SetNRGBA(x, y, color.NRGBA{R: 20, G: 100, B: 80, A: uint8(x * 4)})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	_, mimeType, err := normalizeLogo(encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if mimeType != "image/png" {
		t.Fatalf("transparent logo mime = %q", mimeType)
	}
}

func TestNormalizeLogoRejectsExcessivePixels(t *testing.T) {
	source := image.NewGray(image.Rect(0, 0, 4100, 4100))
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	if encoded.Len() > maxLogoUploadBytes {
		t.Fatalf("compressed fixture is %d bytes", encoded.Len())
	}
	if _, _, err := normalizeLogo(encoded.Bytes()); err != errLogoTooManyPixels {
		t.Fatalf("error = %v, want %v", err, errLogoTooManyPixels)
	}
}
