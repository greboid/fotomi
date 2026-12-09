package media

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/abema/go-mp4"
	"github.com/bep/imagemeta"
)

type Metadata struct {
	// CapturedAt is the capture instant, in the location recorded in the file (or time.Local if none was).
	CapturedAt *time.Time
	Width      int
	Height     int
	Make       string
	Model      string
	Latitude   *float64
	Longitude  *float64
	Duration   time.Duration
}

var imageFormats = map[string]imagemeta.ImageFormat{
	"image/jpeg":          imagemeta.JPEG,
	"image/tiff":          imagemeta.TIFF,
	"image/png":           imagemeta.PNG,
	"image/webp":          imagemeta.WebP,
	"image/heic":          imagemeta.HEIF,
	"image/heif":          imagemeta.HEIF,
	"image/heic-sequence": imagemeta.HEIF,
	"image/heif-sequence": imagemeta.HEIF,
	"image/avif":          imagemeta.AVIF,
	"image/jxl":           imagemeta.JXL,
	"image/gif":           imagemeta.GIF,
	"image/x-adobe-dng":   imagemeta.DNG,
	"image/x-canon-cr2":   imagemeta.CR2,
	"image/x-nikon-nef":   imagemeta.NEF,
	"image/x-sony-arw":    imagemeta.ARW,
	"image/x-pentax-pef":  imagemeta.PEF,
}

// Unsupported formats return empty metadata.
func ExtractMetadata(path, mimeType string) (Metadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return Metadata{}, err
	}
	defer f.Close()

	if format, ok := imageFormats[mimeType]; ok {
		return imageMetadata(f, format)
	}
	if mimeType == "video/mp4" || mimeType == "video/quicktime" || mimeType == "video/3gpp" {
		return mp4Metadata(f)
	}
	return Metadata{}, nil
}

func imageMetadata(r io.ReadSeeker, format imagemeta.ImageFormat) (Metadata, error) {
	var tags imagemeta.Tags
	res, err := imagemeta.Decode(imagemeta.Options{
		R:           r,
		ImageFormat: format,
		Sources:     imagemeta.EXIF | imagemeta.XMP | imagemeta.CONFIG,
		HandleTag: func(ti imagemeta.TagInfo) error {
			tags.Add(ti)
			return nil
		},
		Warnf:   func(string, ...any) {},
		Timeout: 10 * time.Second,
	})
	if err != nil && !errors.Is(err, imagemeta.ErrStopWalking) {
		return Metadata{}, fmt.Errorf("decoding metadata: %w", err)
	}

	md := Metadata{Width: res.ImageConfig.Width, Height: res.ImageConfig.Height}
	if orientation(tags) >= 5 {
		md.Width, md.Height = md.Height, md.Width
	}
	if t, err := tags.GetDateTime(); err == nil && !t.IsZero() {
		md.CapturedAt = &t
	}
	if lat, long, err := tags.GetLatLong(); err == nil && (lat != 0 || long != 0) {
		md.Latitude, md.Longitude = &lat, &long
	}
	exif := tags.EXIF()
	md.Make = tagString(exif["Make"])
	md.Model = tagString(exif["Model"])
	return md, nil
}

func orientation(tags imagemeta.Tags) int {
	switch v := tags.EXIF()["Orientation"].Value.(type) {
	case uint16:
		return int(v)
	case uint32:
		return int(v)
	case int:
		return v
	}
	return 0
}

func tagString(ti imagemeta.TagInfo) string {
	s, _ := ti.Value.(string)
	return strings.TrimSpace(strings.TrimRight(s, "\x00"))
}

var mp4Epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)

func mp4Metadata(r io.ReadSeeker) (Metadata, error) {
	boxes, err := mp4.ExtractBoxWithPayload(r, nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeMvhd()})
	if err != nil {
		return Metadata{}, fmt.Errorf("reading mvhd: %w", err)
	}
	var md Metadata
	for _, b := range boxes {
		mvhd, ok := b.Payload.(*mp4.Mvhd)
		if !ok {
			continue
		}
		if mvhd.Timescale > 0 {
			var d uint64
			if mvhd.GetVersion() == 0 {
				d = uint64(mvhd.DurationV0)
			} else {
				d = mvhd.DurationV1
			}
			md.Duration = time.Duration(float64(d) / float64(mvhd.Timescale) * float64(time.Second))
		}
		if ct := mvhd.GetCreationTime(); ct > 0 {
			t := mp4Epoch.Add(time.Duration(ct) * time.Second)
			md.CapturedAt = &t
		}
	}
	return md, nil
}
