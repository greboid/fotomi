package media

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gabriel-vasile/mimetype"
)

var imageExtensions = map[string]string{
	".3fr":  "image/x-hasselblad-3fr",
	".ari":  "image/x-arriflex-ari",
	".arw":  "image/x-sony-arw",
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".cap":  "image/x-phaseone-cap",
	".cin":  "image/x-phantom-cin",
	".cr2":  "image/x-canon-cr2",
	".cr3":  "image/x-canon-cr3",
	".crw":  "image/x-canon-crw",
	".dcr":  "image/x-kodak-dcr",
	".dng":  "image/x-adobe-dng",
	".erf":  "image/x-epson-erf",
	".fff":  "image/x-hasselblad-fff",
	".gif":  "image/gif",
	".heic": "image/heic",
	".heif": "image/heif",
	".hif":  "image/heif",
	".iiq":  "image/x-phaseone-iiq",
	".insp": "image/jpeg",
	".jp2":  "image/jp2",
	".jpe":  "image/jpeg",
	".jpeg": "image/jpeg",
	".jpg":  "image/jpeg",
	".jxl":  "image/jxl",
	".k25":  "image/x-kodak-k25",
	".kdc":  "image/x-kodak-kdc",
	".mrw":  "image/x-minolta-mrw",
	".nef":  "image/x-nikon-nef",
	".nrw":  "image/x-nikon-nrw",
	".orf":  "image/x-olympus-orf",
	".ori":  "image/x-olympus-ori",
	".pef":  "image/x-pentax-pef",
	".png":  "image/png",
	".psd":  "image/vnd.adobe.photoshop",
	".raf":  "image/x-fuji-raf",
	".raw":  "image/x-panasonic-raw",
	".rw2":  "image/x-panasonic-rw2",
	".rwl":  "image/x-leica-rwl",
	".sr2":  "image/x-sony-sr2",
	".srf":  "image/x-sony-srf",
	".srw":  "image/x-samsung-srw",
	".svg":  "image/svg+xml",
	".tif":  "image/tiff",
	".tiff": "image/tiff",
	".webp": "image/webp",
	".x3f":  "image/x-sigma-x3f",
}

var videoExtensions = map[string]string{
	".3gp":  "video/3gpp",
	".3gpp": "video/3gpp",
	".avi":  "video/x-msvideo",
	".flv":  "video/x-flv",
	".insv": "video/mp4",
	".m2t":  "video/mp2t",
	".m2ts": "video/mp2t",
	".m4v":  "video/x-m4v",
	".mkv":  "video/x-matroska",
	".mov":  "video/quicktime",
	".mp4":  "video/mp4",
	".mpe":  "video/mpeg",
	".mpeg": "video/mpeg",
	".mpg":  "video/mpeg",
	".mts":  "video/mp2t",
	".vob":  "video/mpeg",
	".webm": "video/webm",
	".wmv":  "video/x-ms-wmv",
}

// rawTypes are camera RAW formats, decoded with LibRaw when it is available.
var rawTypes = map[string]bool{}

func init() {
	for _, m := range imageExtensions {
		if strings.HasPrefix(m, "image/x-") {
			rawTypes[m] = true
		}
	}
}

func IsRAW(mimeType string) bool {
	return rawTypes[mimeType]
}

var sidecarExtensions = []string{".xmp"}

type Kind int

const (
	KindUnknown Kind = iota
	KindImage
	KindVideo
)

// Identify falls back to content sniffing.
func Identify(filename, path string) (string, Kind) {
	ext := strings.ToLower(filepath.Ext(filename))
	if m, ok := imageExtensions[ext]; ok {
		return m, KindImage
	}
	if m, ok := videoExtensions[ext]; ok {
		return m, KindVideo
	}
	mt, err := mimetype.DetectFile(path)
	if err != nil {
		return "application/octet-stream", KindUnknown
	}
	m := mt.String()
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = m[:i]
	}
	switch {
	case strings.HasPrefix(m, "image/"):
		return m, KindImage
	case strings.HasPrefix(m, "video/"):
		return m, KindVideo
	}
	return m, KindUnknown
}

func SupportedExtensions() (images, videos, sidecars []string) {
	return slices.Sorted(maps.Keys(imageExtensions)), slices.Sorted(maps.Keys(videoExtensions)), slices.Clone(sidecarExtensions)
}
