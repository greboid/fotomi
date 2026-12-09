// Package libraw is a minimal purego binding to the LibRaw C API for decoding camera RAW files.
package libraw

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

var (
	initOnce sync.Once
	initErr  error

	librawInit          func(flags uint32) uintptr
	librawOpenFile      func(lr uintptr, path string) int32
	librawUnpack        func(lr uintptr) int32
	librawDcrawProcess  func(lr uintptr) int32
	librawMakeMemImage  func(lr uintptr, errc *int32) *processedImage
	librawClearMem      func(img *processedImage)
	librawClose         func(lr uintptr)
	librawStrerror      func(code int32) string
	librawVersion       func() string
	librawGetCamMul     func(lr uintptr, index int32) float32
	librawSetUserMul    func(lr uintptr, index int32, val float32)
	librawSetOutputBps  func(lr uintptr, bps int32)
	libraryCandidates   = []string{"libraw_r.so.25", "libraw_r.so.24", "libraw_r.so.23", "libraw_r.so", "libraw_r.dylib"}
	ErrNotInitialised   = errors.New("LibRaw is not initialised")
	errUnexpectedFormat = errors.New("LibRaw returned an unexpected image format")
)

// Init is safe to call multiple times. An empty path searches the default library names.
func Init(path string) error {
	initOnce.Do(func() {
		initErr = load(path)
	})
	return initErr
}

func Available() bool {
	return Init("") == nil
}

func load(path string) error {
	names := libraryCandidates
	if path != "" {
		names = []string{path}
	}
	var lib uintptr
	var errs []error
	for _, n := range names {
		h, err := purego.Dlopen(n, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			lib = h
			break
		}
		errs = append(errs, err)
	}
	if lib == 0 {
		return fmt.Errorf("loading LibRaw: %w", errors.Join(errs...))
	}
	purego.RegisterLibFunc(&librawInit, lib, "libraw_init")
	purego.RegisterLibFunc(&librawOpenFile, lib, "libraw_open_file")
	purego.RegisterLibFunc(&librawUnpack, lib, "libraw_unpack")
	purego.RegisterLibFunc(&librawDcrawProcess, lib, "libraw_dcraw_process")
	purego.RegisterLibFunc(&librawMakeMemImage, lib, "libraw_dcraw_make_mem_image")
	purego.RegisterLibFunc(&librawClearMem, lib, "libraw_dcraw_clear_mem")
	purego.RegisterLibFunc(&librawClose, lib, "libraw_close")
	purego.RegisterLibFunc(&librawStrerror, lib, "libraw_strerror")
	purego.RegisterLibFunc(&librawVersion, lib, "libraw_version")
	purego.RegisterLibFunc(&librawGetCamMul, lib, "libraw_get_cam_mul")
	purego.RegisterLibFunc(&librawSetUserMul, lib, "libraw_set_user_mul")
	purego.RegisterLibFunc(&librawSetOutputBps, lib, "libraw_set_output_bps")
	return nil
}

func Version() string {
	if !Available() {
		return ""
	}
	return librawVersion()
}

// Image is an 8-bit interleaved RGB image, already rotated to its display orientation.
type Image struct {
	Width, Height int
	Pix           []byte
}

// processedImage mirrors libraw_processed_image_t.
type processedImage struct {
	format   int32
	height   uint16
	width    uint16
	colors   uint16
	bits     uint16
	dataSize uint32
}

const formatBitmap = 2

// Decode demosaics the file using the camera's white balance.
func Decode(path string) (*Image, error) {
	if !Available() {
		return nil, ErrNotInitialised
	}
	// The handle is used from a single thread for its whole life.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	lr := librawInit(0)
	if lr == 0 {
		return nil, errors.New("libraw_init failed")
	}
	defer librawClose(lr)

	check := func(op string, code int32) error {
		if code != 0 {
			return fmt.Errorf("%s: %s", op, librawStrerror(code))
		}
		return nil
	}
	if err := check("opening RAW file", librawOpenFile(lr, path)); err != nil {
		return nil, err
	}
	if err := check("unpacking RAW data", librawUnpack(lr)); err != nil {
		return nil, err
	}
	if g := librawGetCamMul(lr, 1); g > 0 {
		for i := range int32(4) {
			m := librawGetCamMul(lr, i)
			if i == 3 && m == 0 {
				m = g
			}
			librawSetUserMul(lr, i, m)
		}
	}
	librawSetOutputBps(lr, 8)
	if err := check("processing RAW data", librawDcrawProcess(lr)); err != nil {
		return nil, err
	}
	var errc int32
	hdr := librawMakeMemImage(lr, &errc)
	if hdr == nil {
		if errc == 0 {
			return nil, errors.New("rendering RAW image failed")
		}
		return nil, check("rendering RAW image", errc)
	}
	defer librawClearMem(hdr)

	if hdr.format != formatBitmap || hdr.colors != 3 || hdr.bits != 8 {
		return nil, errUnexpectedFormat
	}
	n := int(hdr.width) * int(hdr.height) * 3
	if int(hdr.dataSize) < n {
		return nil, errUnexpectedFormat
	}
	data := unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(hdr), unsafe.Sizeof(processedImage{}))), n)
	return &Image{Width: int(hdr.width), Height: int(hdr.height), Pix: append([]byte(nil), data...)}, nil
}
