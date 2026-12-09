package vips

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func writeTestJPEG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.jpg")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestThumbnail(t *testing.T) {
	if err := Init(); err != nil {
		t.Skipf("libvips unavailable: %v", err)
	}
	path := writeTestJPEG(t, 800, 400)

	img, err := Thumbnail(path, 200, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	if err := img.Materialise(); err != nil {
		t.Fatal(err)
	}
	if img.Width() != 200 || img.Height() != 100 {
		t.Fatalf("got %dx%d, want 200x100", img.Width(), img.Height())
	}

	small, err := img.Thumbnail(50, 50)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	if small.Width() != 50 || small.Height() != 25 {
		t.Fatalf("got %dx%d, want 50x25", small.Width(), small.Height())
	}

	for name, enc := range map[string]func() ([]byte, error){
		"jpeg": func() ([]byte, error) { return img.JPEG(80) },
		"webp": func() ([]byte, error) { return img.WebP(80) },
		"png":  img.PNG,
	} {
		data, err := enc()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("%s: empty output", name)
		}
	}
}

func TestThumbnailMissingFile(t *testing.T) {
	if err := Init(); err != nil {
		t.Skipf("libvips unavailable: %v", err)
	}
	if _, err := Thumbnail(filepath.Join(t.TempDir(), "missing.jpg"), 10, 10); err == nil {
		t.Fatal("expected error")
	}
}
