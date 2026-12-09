// Variadic libvips functions are bound with fixed signatures; this is only valid for integer and pointer
// varargs on the SysV amd64 and AAPCS64 Linux ABIs.
package vips

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	sizeDown = 2
	keepNone = 0
)

var (
	initOnce sync.Once
	initErr  error

	vipsInit              func(name string) int32
	vipsVersionString     func() string
	vipsErrorBuffer       func() string
	vipsErrorClear        func()
	vipsCacheSetMax       func(int32)
	vipsThumbnail         func(filename string, out *uintptr, width int32, k1 string, v1 int32, k2 string, v2 int32, end uintptr) int32
	vipsThumbnailImage    func(in uintptr, out *uintptr, width int32, k1 string, v1 int32, k2 string, v2 int32, end uintptr) int32
	vipsImageCopyMemory   func(in uintptr) uintptr
	vipsImageNewFromMem   func(data *byte, size uint64, width, height, bands, format int32) uintptr
	vipsImageGetWidth     func(in uintptr) int32
	vipsImageGetHeight    func(in uintptr) int32
	vipsJpegsaveBuffer    func(in uintptr, buf **byte, size *uint64, k1 string, v1 int32, k2 string, v2 int32, end uintptr) int32
	vipsWebpsaveBuffer    func(in uintptr, buf **byte, size *uint64, k1 string, v1 int32, k2 string, v2 int32, end uintptr) int32
	vipsPngsaveBuffer     func(in uintptr, buf **byte, size *uint64, k1 string, v1 int32, end uintptr) int32
	gObjectUnref          func(obj uintptr)
	gFree                 func(ptr *byte)
	libraryCandidates     = []string{"libvips.so.42", "libvips.42.dylib"}
	gobjectCandidates     = []string{"libgobject-2.0.so.0", "libgobject-2.0.0.dylib"}
	glibCandidates        = []string{"libglib-2.0.so.0", "libglib-2.0.0.dylib"}
	ErrNotInitialised     = errors.New("libvips is not initialised")
	supportedMinorVersion = 15
)

// Init is safe to call multiple times.
func Init() error {
	initOnce.Do(func() {
		initErr = load()
	})
	return initErr
}

func open(names []string) (uintptr, error) {
	var errs []error
	for _, n := range names {
		h, err := purego.Dlopen(n, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			return h, nil
		}
		errs = append(errs, err)
	}
	return 0, errors.Join(errs...)
}

func load() error {
	lib, err := open(libraryCandidates)
	if err != nil {
		return fmt.Errorf("loading libvips: %w", err)
	}
	gobject, err := open(gobjectCandidates)
	if err != nil {
		return fmt.Errorf("loading gobject: %w", err)
	}
	glib, err := open(glibCandidates)
	if err != nil {
		return fmt.Errorf("loading glib: %w", err)
	}

	purego.RegisterLibFunc(&vipsInit, lib, "vips_init")
	purego.RegisterLibFunc(&vipsVersionString, lib, "vips_version_string")
	purego.RegisterLibFunc(&vipsErrorBuffer, lib, "vips_error_buffer")
	purego.RegisterLibFunc(&vipsErrorClear, lib, "vips_error_clear")
	purego.RegisterLibFunc(&vipsCacheSetMax, lib, "vips_cache_set_max")
	purego.RegisterLibFunc(&vipsThumbnail, lib, "vips_thumbnail")
	purego.RegisterLibFunc(&vipsThumbnailImage, lib, "vips_thumbnail_image")
	purego.RegisterLibFunc(&vipsImageCopyMemory, lib, "vips_image_copy_memory")
	purego.RegisterLibFunc(&vipsImageNewFromMem, lib, "vips_image_new_from_memory_copy")
	purego.RegisterLibFunc(&vipsImageGetWidth, lib, "vips_image_get_width")
	purego.RegisterLibFunc(&vipsImageGetHeight, lib, "vips_image_get_height")
	purego.RegisterLibFunc(&vipsJpegsaveBuffer, lib, "vips_jpegsave_buffer")
	purego.RegisterLibFunc(&vipsWebpsaveBuffer, lib, "vips_webpsave_buffer")
	purego.RegisterLibFunc(&vipsPngsaveBuffer, lib, "vips_pngsave_buffer")
	purego.RegisterLibFunc(&gObjectUnref, gobject, "g_object_unref")
	purego.RegisterLibFunc(&gFree, glib, "g_free")

	if vipsInit("fotomi") != 0 {
		return fmt.Errorf("vips_init: %w", lastError())
	}
	var major, minor int
	if _, err := fmt.Sscanf(vipsVersionString(), "%d.%d", &major, &minor); err != nil {
		return fmt.Errorf("parsing libvips version %q: %w", vipsVersionString(), err)
	}
	if major < 8 || (major == 8 && minor < supportedMinorVersion) {
		return fmt.Errorf("libvips %s is too old, need 8.%d+", vipsVersionString(), supportedMinorVersion)
	}
	// Operation caching only helps repeated identical operations, which we never perform.
	vipsCacheSetMax(0)
	return nil
}

func Version() string {
	if Init() != nil {
		return ""
	}
	return vipsVersionString()
}

func lastError() error {
	msg := strings.TrimSpace(vipsErrorBuffer())
	vipsErrorClear()
	if msg == "" {
		msg = "unknown libvips error"
	}
	return errors.New(msg)
}

// Callers must call Close.
type Image struct {
	ptr uintptr
}

// Thumbnail applies EXIF orientation and never enlarges.
func Thumbnail(path string, width, height int) (*Image, error) {
	if err := Init(); err != nil {
		return nil, err
	}
	var out uintptr
	if vipsThumbnail(path, &out, int32(width), "height", int32(height), "size", sizeDown, 0) != 0 {
		return nil, lastError()
	}
	return &Image{ptr: out}, nil
}

const formatUchar = 0

// FromRGB copies 8-bit interleaved RGB pixels into a new image.
func FromRGB(pix []byte, width, height int) (*Image, error) {
	if err := Init(); err != nil {
		return nil, err
	}
	if len(pix) < width*height*3 || width <= 0 || height <= 0 {
		return nil, errors.New("pixel buffer does not match the image size")
	}
	out := vipsImageNewFromMem(&pix[0], uint64(len(pix)), int32(width), int32(height), 3, formatUchar)
	if out == 0 {
		return nil, lastError()
	}
	return &Image{ptr: out}, nil
}

func (i *Image) Thumbnail(width, height int) (*Image, error) {
	var out uintptr
	if vipsThumbnailImage(i.ptr, &out, int32(width), "height", int32(height), "size", sizeDown, 0) != 0 {
		return nil, lastError()
	}
	return &Image{ptr: out}, nil
}

// Materialise renders the image into memory so it can be reused by multiple operations cheaply.
func (i *Image) Materialise() error {
	out := vipsImageCopyMemory(i.ptr)
	if out == 0 {
		return lastError()
	}
	gObjectUnref(i.ptr)
	i.ptr = out
	return nil
}

func (i *Image) Width() int  { return int(vipsImageGetWidth(i.ptr)) }
func (i *Image) Height() int { return int(vipsImageGetHeight(i.ptr)) }

// JPEG strips metadata.
func (i *Image) JPEG(quality int) ([]byte, error) {
	return save(func(buf **byte, size *uint64) int32 {
		return vipsJpegsaveBuffer(i.ptr, buf, size, "Q", int32(quality), "keep", keepNone, 0)
	})
}

// WebP strips metadata.
func (i *Image) WebP(quality int) ([]byte, error) {
	return save(func(buf **byte, size *uint64) int32 {
		return vipsWebpsaveBuffer(i.ptr, buf, size, "Q", int32(quality), "keep", keepNone, 0)
	})
}

// PNG strips metadata.
func (i *Image) PNG() ([]byte, error) {
	return save(func(buf **byte, size *uint64) int32 {
		return vipsPngsaveBuffer(i.ptr, buf, size, "keep", keepNone, 0)
	})
}

// save copies the buffer written by fn into Go memory and frees the original.
func save(fn func(buf **byte, size *uint64) int32) ([]byte, error) {
	var buf *byte
	var size uint64
	if fn(&buf, &size) != 0 {
		return nil, lastError()
	}
	defer gFree(buf)
	return append([]byte(nil), unsafe.Slice(buf, size)...), nil
}

func (i *Image) Close() {
	if i.ptr != 0 {
		gObjectUnref(i.ptr)
		i.ptr = 0
	}
}
