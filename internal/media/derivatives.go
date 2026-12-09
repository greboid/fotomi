package media

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/png"
	"log/slog"
	"os"
	"os/exec"

	"go.n16f.net/thumbhash"

	"g5d.dev/fotomi/internal/libraw"
	"g5d.dev/fotomi/internal/vips"
)

const (
	PreviewSize   = 1440
	ThumbnailSize = 250
	// unbounded is used as the box size for the unconstrained dimension when sizing by the shortest side.
	unbounded = 10_000_000
)

type Derivatives struct {
	Preview   []byte // JPEG
	Thumbnail []byte // WebP
	Thumbhash []byte
	// Preview dimensions, after orientation.
	Width  int
	Height int
}

type Generator struct {
	FFmpegPath string
	TempDir    string
}

func (g *Generator) Generate(ctx context.Context, path, mimeType string, kind Kind) (*Derivatives, error) {
	src := path
	if kind == KindVideo {
		frame, err := g.extractFrame(ctx, path)
		if err != nil {
			return nil, err
		}
		defer os.Remove(frame)
		src = frame
	}

	preview, err := loadPreview(src, mimeType)
	if err != nil {
		return nil, fmt.Errorf("generating preview: %w", err)
	}
	defer preview.Close()
	if err := preview.Materialise(); err != nil {
		return nil, fmt.Errorf("decoding preview: %w", err)
	}

	d := &Derivatives{Width: preview.Width(), Height: preview.Height()}
	if d.Preview, err = preview.JPEG(80); err != nil {
		return nil, fmt.Errorf("encoding preview: %w", err)
	}

	tw, th := ThumbnailSize, unbounded
	if d.Width > d.Height {
		tw, th = unbounded, ThumbnailSize
	}
	thumb, err := preview.Thumbnail(tw, th)
	if err != nil {
		return nil, fmt.Errorf("generating thumbnail: %w", err)
	}
	defer thumb.Close()
	if d.Thumbnail, err = thumb.WebP(80); err != nil {
		return nil, fmt.Errorf("encoding thumbnail: %w", err)
	}

	if d.Thumbhash, err = makeThumbhash(preview); err != nil {
		return nil, fmt.Errorf("generating thumbhash: %w", err)
	}
	return d, nil
}

// loadPreview decodes RAW files with LibRaw if it is available, falling back to libvips.
func loadPreview(path, mimeType string) (*vips.Image, error) {
	if IsRAW(mimeType) && libraw.Available() {
		img, err := decodeRAW(path)
		if err == nil {
			return img, nil
		}
		slog.Warn("Unable to decode RAW file with LibRaw, falling back to libvips", "path", path, "error", err)
	}
	return vips.Thumbnail(path, PreviewSize, PreviewSize)
}

func decodeRAW(path string) (*vips.Image, error) {
	raw, err := libraw.Decode(path)
	if err != nil {
		return nil, err
	}
	full, err := vips.FromRGB(raw.Pix, raw.Width, raw.Height)
	if err != nil {
		return nil, err
	}
	defer full.Close()
	return full.Thumbnail(PreviewSize, PreviewSize)
}

func makeThumbhash(src *vips.Image) ([]byte, error) {
	small, err := src.Thumbnail(100, 100)
	if err != nil {
		return nil, err
	}
	defer small.Close()
	data, err := small.PNG()
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return thumbhash.EncodeImage(img), nil
}

func (g *Generator) extractFrame(ctx context.Context, path string) (string, error) {
	if g.FFmpegPath == "" {
		return "", fmt.Errorf("ffmpeg is not available")
	}
	f, err := os.CreateTemp(g.TempDir, "frame-*.jpg")
	if err != nil {
		return "", err
	}
	out := f.Name()
	_ = f.Close()

	cmd := exec.CommandContext(ctx, g.FFmpegPath,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", path,
		"-map", "0:v:0",
		"-vf", "thumbnail=30",
		"-frames:v", "1",
		"-q:v", "2",
		"-y", out,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(out)
		return "", fmt.Errorf("ffmpeg: %w: %s", err, bytes.TrimSpace(output))
	}
	return out, nil
}

func FindFFmpeg(configured string) string {
	p, err := exec.LookPath(configured)
	if err != nil {
		return ""
	}
	return p
}

// FullSizeJPEG decodes the image at its original size and encodes it as a JPEG without metadata.
func FullSizeJPEG(path, mimeType string) ([]byte, error) {
	var img *vips.Image
	var err error
	if IsRAW(mimeType) && libraw.Available() {
		var raw *libraw.Image
		if raw, err = libraw.Decode(path); err == nil {
			img, err = vips.FromRGB(raw.Pix, raw.Width, raw.Height)
		}
	}
	if img == nil {
		img, err = vips.Thumbnail(path, unbounded, unbounded)
	}
	if err != nil {
		return nil, err
	}
	defer img.Close()
	return img.JPEG(90)
}
