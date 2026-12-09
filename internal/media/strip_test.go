package media

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"g5d.dev/fotomi/internal/vips"
)

func TestFullSizeJPEG(t *testing.T) {
	if err := vips.Init(); err != nil {
		t.Skipf("libvips unavailable: %v", err)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 3000, 1000)), nil); err != nil {
		t.Fatal(err)
	}
	// An APP1 segment holding an empty little-endian TIFF directory.
	tiff := []byte("Exif\x00\x00II*\x00\x08\x00\x00\x00\x00\x00\x00\x00\x00\x00")
	app1 := append([]byte{0xFF, 0xE1, 0, byte(len(tiff) + 2)}, tiff...)
	data := append(append([]byte{0xFF, 0xD8}, app1...), buf.Bytes()[2:]...)
	path := filepath.Join(t.TempDir(), "exif.jpg")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := FullSizeJPEG(path, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("Exif\x00\x00")) {
		t.Error("output still has EXIF")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || cfg.Width != 3000 || cfg.Height != 1000 {
		t.Fatalf("output is %+v: %v", cfg, err)
	}
}

func TestStripMetadata(t *testing.T) {
	ffmpeg := ffmpegOrSkip(t)
	src := makeVideo(t, ffmpeg, "src.mov", 320, 240, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac",
		"-metadata", "location=+51.5074-000.1278/", "-metadata", "title=Secret", "-metadata:s:v", "handler_name=Phone")
	dst := filepath.Join(t.TempDir(), "out.mp4")
	if err := (&Generator{FFmpegPath: ffmpeg}).StripMetadata(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	probe := func(path string) string {
		out, err := exec.Command(filepath.Join(filepath.Dir(ffmpeg), "ffprobe"), "-v", "error", "-show_entries",
			"format_tags:stream_tags", "-of", "default", path).CombinedOutput()
		if err != nil {
			t.Skipf("ffprobe unavailable: %v %s", err, out)
		}
		return string(out)
	}
	if before := probe(src); !bytes.Contains([]byte(before), []byte("51.5074")) {
		t.Fatalf("sample has no location: %s", before)
	}
	after := probe(dst)
	for _, s := range []string{"51.5074", "Secret", "Phone", "creation_time"} {
		if bytes.Contains([]byte(after), []byte(s)) {
			t.Errorf("output still has %q:\n%s", s, after)
		}
	}
	data, _ := os.ReadFile(dst)
	if bytes.Contains(data, []byte("51.5074")) {
		t.Error("output file contains the location")
	}
}
