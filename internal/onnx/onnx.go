// Package onnx is a minimal purego binding to the ONNX Runtime C API for CPU inference.
package onnx

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// apiVersion is the OrtApi version requested. Function table indices below are stable across later versions.
const apiVersion = 18

// Indices into the OrtApi function table, from onnxruntime_c_api.h.
const (
	idxGetErrorMessage                  = 2
	idxCreateEnv                        = 3
	idxDisableTelemetryEvents           = 6
	idxCreateSession                    = 7
	idxRun                              = 9
	idxCreateSessionOptions             = 10
	idxSetSessionGraphOptimizationLevel = 23
	idxSetIntraOpNumThreads             = 24
	idxSetInterOpNumThreads             = 25
	idxSessionGetInputCount             = 30
	idxSessionGetOutputCount            = 31
	idxSessionGetInputTypeInfo          = 33
	idxSessionGetOutputTypeInfo         = 34
	idxSessionGetInputName              = 36
	idxSessionGetOutputName             = 37
	idxCreateTensorWithDataAsOrtValue   = 49
	idxGetTensorMutableData             = 51
	idxCastTypeInfoToTensorInfo         = 55
	idxGetTensorElementType             = 60
	idxGetDimensionsCount               = 61
	idxGetDimensions                    = 62
	idxGetTensorShapeElementCount       = 64
	idxGetTensorTypeAndShape            = 65
	idxCreateCpuMemoryInfo              = 69
	idxAllocatorFree                    = 76
	idxGetAllocatorWithDefaultOptions   = 78
	idxReleaseEnv                       = 92
	idxReleaseStatus                    = 93
	idxReleaseMemoryInfo                = 94
	idxReleaseSession                   = 95
	idxReleaseValue                     = 96
	idxReleaseTypeInfo                  = 98
	idxReleaseTensorTypeAndShapeInfo    = 99
	idxReleaseSessionOptions            = 100
	apiTableSize                        = 101
)

const (
	loggingLevelWarning = 2
	optimizationAll     = 99
	arenaAllocator      = 1
	memTypeDefault      = 0
)

type ElementType int32

const (
	Float32 ElementType = 1
	Uint8   ElementType = 2
	Int32   ElementType = 6
	Int64   ElementType = 7
)

func (e ElementType) size() int {
	switch e {
	case Int64:
		return 8
	case Uint8:
		return 1
	}
	return 4
}

type apiBase struct {
	getAPI           uintptr
	getVersionString uintptr
}

type apiTable [apiTableSize]uintptr

var (
	initOnce sync.Once
	initErr  error
	version  string

	env       uintptr
	memInfo   uintptr
	allocator uintptr

	getErrorMessage                  func(status uintptr) string
	createEnv                        func(level int32, logID string, out *uintptr) uintptr
	disableTelemetryEvents           func(env uintptr) uintptr
	createSession                    func(env uintptr, path string, options uintptr, out *uintptr) uintptr
	run                              func(session, runOptions uintptr, inputNames **byte, inputs *uintptr, inputCount uintptr, outputNames **byte, outputCount uintptr, outputs *uintptr) uintptr
	createSessionOptions             func(out *uintptr) uintptr
	setSessionGraphOptimizationLevel func(options uintptr, level int32) uintptr
	setIntraOpNumThreads             func(options uintptr, n int32) uintptr
	setInterOpNumThreads             func(options uintptr, n int32) uintptr
	sessionGetInputCount             func(session uintptr, out *uintptr) uintptr
	sessionGetOutputCount            func(session uintptr, out *uintptr) uintptr
	sessionGetInputTypeInfo          func(session, index uintptr, out *uintptr) uintptr
	sessionGetOutputTypeInfo         func(session, index uintptr, out *uintptr) uintptr
	sessionGetInputName              func(session, index, allocator uintptr, out **byte) uintptr
	sessionGetOutputName             func(session, index, allocator uintptr, out **byte) uintptr
	createTensorWithDataAsOrtValue   func(info uintptr, data unsafe.Pointer, length uintptr, shape *int64, shapeLen uintptr, typ ElementType, out *uintptr) uintptr
	getTensorMutableData             func(value uintptr, out *unsafe.Pointer) uintptr
	castTypeInfoToTensorInfo         func(typeInfo uintptr, out *uintptr) uintptr
	getTensorElementType             func(info uintptr, out *ElementType) uintptr
	getDimensionsCount               func(info uintptr, out *uintptr) uintptr
	getDimensions                    func(info uintptr, out *int64, n uintptr) uintptr
	getTensorShapeElementCount       func(info uintptr, out *uintptr) uintptr
	getTensorTypeAndShape            func(value uintptr, out *uintptr) uintptr
	createCPUMemoryInfo              func(allocatorType, memType int32, out *uintptr) uintptr
	allocatorFree                    func(allocator uintptr, ptr *byte) uintptr
	getAllocatorWithDefaultOptions   func(out *uintptr) uintptr
	releaseStatus                    func(uintptr)
	releaseSession                   func(uintptr)
	releaseValue                     func(uintptr)
	releaseTypeInfo                  func(uintptr)
	releaseTensorTypeAndShapeInfo    func(uintptr)
	releaseSessionOptions            func(uintptr)
)

var DefaultLibraries = []string{"libonnxruntime.so", "libonnxruntime.so.1", "libonnxruntime.dylib"}

// Init falls back to DefaultLibraries if path is empty. Only the first call has any effect.
func Init(path string) error {
	initOnce.Do(func() {
		initErr = load(path)
	})
	return initErr
}

func Version() string {
	return version
}

func load(path string) error {
	candidates := DefaultLibraries
	if path != "" {
		candidates = []string{path}
	}
	var lib uintptr
	var errs []error
	for _, c := range candidates {
		h, err := purego.Dlopen(c, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			lib = h
			break
		}
		errs = append(errs, err)
	}
	if lib == 0 {
		return fmt.Errorf("loading onnxruntime: %w", errors.Join(errs...))
	}

	var getAPIBase func() *apiBase
	purego.RegisterLibFunc(&getAPIBase, lib, "OrtGetApiBase")
	base := getAPIBase()
	var getAPI func(uint32) *apiTable
	var getVersionString func() string
	purego.RegisterFunc(&getAPI, base.getAPI)
	purego.RegisterFunc(&getVersionString, base.getVersionString)
	version = getVersionString()
	api := getAPI(apiVersion)
	if api == nil {
		return fmt.Errorf("onnxruntime %s does not support API version %d", version, apiVersion)
	}

	bind := func(fn any, idx int) { purego.RegisterFunc(fn, api[idx]) }
	bind(&getErrorMessage, idxGetErrorMessage)
	bind(&createEnv, idxCreateEnv)
	bind(&disableTelemetryEvents, idxDisableTelemetryEvents)
	bind(&createSession, idxCreateSession)
	bind(&run, idxRun)
	bind(&createSessionOptions, idxCreateSessionOptions)
	bind(&setSessionGraphOptimizationLevel, idxSetSessionGraphOptimizationLevel)
	bind(&setIntraOpNumThreads, idxSetIntraOpNumThreads)
	bind(&setInterOpNumThreads, idxSetInterOpNumThreads)
	bind(&sessionGetInputCount, idxSessionGetInputCount)
	bind(&sessionGetOutputCount, idxSessionGetOutputCount)
	bind(&sessionGetInputTypeInfo, idxSessionGetInputTypeInfo)
	bind(&sessionGetOutputTypeInfo, idxSessionGetOutputTypeInfo)
	bind(&sessionGetInputName, idxSessionGetInputName)
	bind(&sessionGetOutputName, idxSessionGetOutputName)
	bind(&createTensorWithDataAsOrtValue, idxCreateTensorWithDataAsOrtValue)
	bind(&getTensorMutableData, idxGetTensorMutableData)
	bind(&castTypeInfoToTensorInfo, idxCastTypeInfoToTensorInfo)
	bind(&getTensorElementType, idxGetTensorElementType)
	bind(&getDimensionsCount, idxGetDimensionsCount)
	bind(&getDimensions, idxGetDimensions)
	bind(&getTensorShapeElementCount, idxGetTensorShapeElementCount)
	bind(&getTensorTypeAndShape, idxGetTensorTypeAndShape)
	bind(&createCPUMemoryInfo, idxCreateCpuMemoryInfo)
	bind(&allocatorFree, idxAllocatorFree)
	bind(&getAllocatorWithDefaultOptions, idxGetAllocatorWithDefaultOptions)
	bind(&releaseStatus, idxReleaseStatus)
	bind(&releaseSession, idxReleaseSession)
	bind(&releaseValue, idxReleaseValue)
	bind(&releaseTypeInfo, idxReleaseTypeInfo)
	bind(&releaseTensorTypeAndShapeInfo, idxReleaseTensorTypeAndShapeInfo)
	bind(&releaseSessionOptions, idxReleaseSessionOptions)

	if err := check(createEnv(loggingLevelWarning, "fotomi", &env)); err != nil {
		return fmt.Errorf("creating environment: %w", err)
	}
	_ = check(disableTelemetryEvents(env))
	if err := check(createCPUMemoryInfo(arenaAllocator, memTypeDefault, &memInfo)); err != nil {
		return fmt.Errorf("creating memory info: %w", err)
	}
	if err := check(getAllocatorWithDefaultOptions(&allocator)); err != nil {
		return fmt.Errorf("getting allocator: %w", err)
	}
	return nil
}

func check(status uintptr) error {
	if status == 0 {
		return nil
	}
	defer releaseStatus(status)
	return errors.New(getErrorMessage(status))
}

// Dynamic dimensions are -1.
type Info struct {
	Name  string
	Type  ElementType
	Shape []int64
}

// Session.Run may be called concurrently.
type Session struct {
	ptr         uintptr
	Inputs      []Info
	Outputs     []Info
	inputNames  [][]byte
	outputNames [][]byte
}

type Options struct {
	// Zero uses the runtime default.
	Threads int
}

func NewSession(path string, opts Options) (*Session, error) {
	if err := Init(""); err != nil {
		return nil, err
	}
	var options uintptr
	if err := check(createSessionOptions(&options)); err != nil {
		return nil, err
	}
	defer releaseSessionOptions(options)
	if err := check(setSessionGraphOptimizationLevel(options, optimizationAll)); err != nil {
		return nil, err
	}
	if opts.Threads > 0 {
		if err := check(setIntraOpNumThreads(options, int32(opts.Threads))); err != nil {
			return nil, err
		}
		if err := check(setInterOpNumThreads(options, 1)); err != nil {
			return nil, err
		}
	}
	s := &Session{}
	if err := check(createSession(env, path, options, &s.ptr)); err != nil {
		return nil, fmt.Errorf("loading %s: %w", path, err)
	}
	var err error
	if s.Inputs, err = s.describe(sessionGetInputCount, sessionGetInputName, sessionGetInputTypeInfo); err != nil {
		s.Close()
		return nil, err
	}
	if s.Outputs, err = s.describe(sessionGetOutputCount, sessionGetOutputName, sessionGetOutputTypeInfo); err != nil {
		s.Close()
		return nil, err
	}
	for _, in := range s.Inputs {
		s.inputNames = append(s.inputNames, append([]byte(in.Name), 0))
	}
	for _, out := range s.Outputs {
		s.outputNames = append(s.outputNames, append([]byte(out.Name), 0))
	}
	return s, nil
}

func (s *Session) describe(
	count func(uintptr, *uintptr) uintptr,
	name func(uintptr, uintptr, uintptr, **byte) uintptr,
	typeInfo func(uintptr, uintptr, *uintptr) uintptr,
) ([]Info, error) {
	var n uintptr
	if err := check(count(s.ptr, &n)); err != nil {
		return nil, err
	}
	infos := make([]Info, n)
	for i := range n {
		var p *byte
		if err := check(name(s.ptr, i, allocator, &p)); err != nil {
			return nil, err
		}
		infos[i].Name = goString(p)
		_ = check(allocatorFree(allocator, p))

		var ti uintptr
		if err := check(typeInfo(s.ptr, i, &ti)); err != nil {
			return nil, err
		}
		// The tensor info is owned by the type info.
		var tensorInfo uintptr
		err := check(castTypeInfoToTensorInfo(ti, &tensorInfo))
		if err == nil && tensorInfo != 0 {
			infos[i].Type, infos[i].Shape, err = tensorShape(tensorInfo)
		}
		releaseTypeInfo(ti)
		if err != nil {
			return nil, err
		}
	}
	return infos, nil
}

func tensorShape(info uintptr) (ElementType, []int64, error) {
	var typ ElementType
	if err := check(getTensorElementType(info, &typ)); err != nil {
		return 0, nil, err
	}
	var n uintptr
	if err := check(getDimensionsCount(info, &n)); err != nil {
		return 0, nil, err
	}
	shape := make([]int64, n)
	if n > 0 {
		if err := check(getDimensions(info, &shape[0], n)); err != nil {
			return 0, nil, err
		}
	}
	return typ, shape, nil
}

func goString(p *byte) string {
	if p == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}

func (s *Session) Close() {
	if s.ptr != 0 {
		releaseSession(s.ptr)
		s.ptr = 0
	}
}

// Exactly one data slice is set, matching Type.
type Tensor struct {
	Type    ElementType
	Shape   []int64
	Float32 []float32
	Uint8   []uint8
	Int32   []int32
	Int64   []int64
}

func NewFloat32(data []float32, shape ...int64) Tensor {
	return Tensor{Type: Float32, Shape: shape, Float32: data}
}

func NewUint8(data []uint8, shape ...int64) Tensor {
	return Tensor{Type: Uint8, Shape: shape, Uint8: data}
}

func NewInt64(data []int64, shape ...int64) Tensor {
	return Tensor{Type: Int64, Shape: shape, Int64: data}
}

func NewInt32(data []int32, shape ...int64) Tensor {
	return Tensor{Type: Int32, Shape: shape, Int32: data}
}

func (t Tensor) data() (unsafe.Pointer, int) {
	switch t.Type {
	case Float32:
		return unsafe.Pointer(unsafe.SliceData(t.Float32)), len(t.Float32)
	case Uint8:
		return unsafe.Pointer(unsafe.SliceData(t.Uint8)), len(t.Uint8)
	case Int32:
		return unsafe.Pointer(unsafe.SliceData(t.Int32)), len(t.Int32)
	case Int64:
		return unsafe.Pointer(unsafe.SliceData(t.Int64)), len(t.Int64)
	}
	return nil, 0
}

// Inputs and outputs are in the order of s.Inputs and s.Outputs.
func (s *Session) Run(inputs ...Tensor) ([]Tensor, error) {
	if len(inputs) != len(s.Inputs) {
		return nil, fmt.Errorf("model takes %d inputs, got %d", len(s.Inputs), len(inputs))
	}
	// ONNX Runtime reads input buffers and name arrays during Run, so they must not move.
	var pinner runtime.Pinner
	defer pinner.Unpin()

	values := make([]uintptr, len(inputs))
	defer func() {
		for _, v := range values {
			if v != 0 {
				releaseValue(v)
			}
		}
	}()
	for i, t := range inputs {
		if t.Type != s.Inputs[i].Type {
			return nil, fmt.Errorf("input %s has type %d, want %d", s.Inputs[i].Name, t.Type, s.Inputs[i].Type)
		}
		ptr, n := t.data()
		want := int64(1)
		for _, d := range t.Shape {
			want *= d
		}
		if int64(n) != want || n == 0 {
			return nil, fmt.Errorf("input %s has %d elements, shape %v needs %d", s.Inputs[i].Name, n, t.Shape, want)
		}
		pinner.Pin(ptr)
		pinner.Pin(&t.Shape[0])
		if err := check(createTensorWithDataAsOrtValue(memInfo, ptr, uintptr(n*t.Type.size()),
			&t.Shape[0], uintptr(len(t.Shape)), t.Type, &values[i])); err != nil {
			return nil, err
		}
	}

	inNames := s.namePointers(s.inputNames, &pinner)
	outNames := s.namePointers(s.outputNames, &pinner)
	outputs := make([]uintptr, len(s.Outputs))
	pinner.Pin(&values[0])
	pinner.Pin(&outputs[0])
	if err := check(run(s.ptr, 0, &inNames[0], &values[0], uintptr(len(values)), &outNames[0],
		uintptr(len(outputs)), &outputs[0])); err != nil {
		return nil, err
	}
	defer func() {
		for _, v := range outputs {
			if v != 0 {
				releaseValue(v)
			}
		}
	}()

	result := make([]Tensor, len(outputs))
	for i, v := range outputs {
		t, err := readTensor(v)
		if err != nil {
			return nil, fmt.Errorf("reading output %s: %w", s.Outputs[i].Name, err)
		}
		result[i] = t
	}
	return result, nil
}

func (s *Session) namePointers(names [][]byte, pinner *runtime.Pinner) []*byte {
	ptrs := make([]*byte, len(names))
	for i, n := range names {
		pinner.Pin(&n[0])
		ptrs[i] = &n[0]
	}
	pinner.Pin(&ptrs[0])
	return ptrs
}

func readTensor(v uintptr) (Tensor, error) {
	var info uintptr
	if err := check(getTensorTypeAndShape(v, &info)); err != nil {
		return Tensor{}, err
	}
	defer releaseTensorTypeAndShapeInfo(info)
	typ, shape, err := tensorShape(info)
	if err != nil {
		return Tensor{}, err
	}
	var count uintptr
	if err := check(getTensorShapeElementCount(info, &count)); err != nil {
		return Tensor{}, err
	}
	var p unsafe.Pointer
	if err := check(getTensorMutableData(v, &p)); err != nil {
		return Tensor{}, err
	}
	t := Tensor{Type: typ, Shape: shape}
	if count == 0 {
		return t, nil
	}
	switch typ {
	case Float32:
		t.Float32 = append([]float32(nil), unsafe.Slice((*float32)(p), count)...)
	case Uint8:
		t.Uint8 = append([]uint8(nil), unsafe.Slice((*uint8)(p), count)...)
	case Int32:
		t.Int32 = append([]int32(nil), unsafe.Slice((*int32)(p), count)...)
	case Int64:
		t.Int64 = append([]int64(nil), unsafe.Slice((*int64)(p), count)...)
	default:
		return Tensor{}, fmt.Errorf("unsupported element type %d", typ)
	}
	return t, nil
}
