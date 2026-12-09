package media

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"g5d.dev/fotomi/internal/libraw"
	"g5d.dev/fotomi/internal/vips"
)

func TestIdentify(t *testing.T) {
	tests := []struct {
		name     string
		wantMime string
		wantKind Kind
	}{
		{"IMG_0001.HEIC", "image/heic", KindImage},
		{"clip.MOV", "video/quicktime", KindVideo},
		{"photo.dng", "image/x-adobe-dng", KindImage},
	}
	for _, tt := range tests {
		gotMime, gotKind := Identify(tt.name, "")
		if gotMime != tt.wantMime || gotKind != tt.wantKind {
			t.Errorf("Identify(%q) = %q, %v; want %q, %v", tt.name, gotMime, gotKind, tt.wantMime, tt.wantKind)
		}
	}
}

func TestGenerateImage(t *testing.T) {
	if err := vips.Init(); err != nil {
		t.Skipf("libvips unavailable: %v", err)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 3000, 1000)), nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wide.jpg")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := (&Generator{}).Generate(context.Background(), path, "image/jpeg", KindImage)
	if err != nil {
		t.Fatal(err)
	}
	if d.Width != PreviewSize || d.Height != PreviewSize/3 {
		t.Fatalf("preview is %dx%d", d.Width, d.Height)
	}
	thumb, _, err := image.DecodeConfig(bytes.NewReader(d.Preview))
	if err != nil || thumb.Width != PreviewSize {
		t.Fatalf("preview decode: %v %+v", err, thumb)
	}
	if len(d.Thumbnail) == 0 || len(d.Thumbhash) == 0 {
		t.Fatal("missing thumbnail or thumbhash")
	}
}

// TestGenerateRAW needs FOTOMI_RAW_SAMPLE to name a camera RAW file.
func TestGenerateRAW(t *testing.T) {
	path := os.Getenv("FOTOMI_RAW_SAMPLE")
	if path == "" {
		t.Skip("FOTOMI_RAW_SAMPLE is not set")
	}
	if err := vips.Init(); err != nil {
		t.Skipf("libvips unavailable: %v", err)
	}
	if !libraw.Available() {
		t.Skip("LibRaw unavailable")
	}
	mimeType, _ := Identify(path, path)
	if !IsRAW(mimeType) {
		t.Fatalf("%s is %s, not a RAW type", path, mimeType)
	}
	raw, err := libraw.Decode(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := (&Generator{}).Generate(context.Background(), path, mimeType, KindImage)
	if err != nil {
		t.Fatal(err)
	}
	wantLandscape := raw.Width >= raw.Height
	if max(d.Width, d.Height) != min(PreviewSize, max(raw.Width, raw.Height)) || (d.Width >= d.Height) != wantLandscape {
		t.Fatalf("preview is %dx%d for a %dx%d RAW", d.Width, d.Height, raw.Width, raw.Height)
	}
}
