//go:build darwin && !ios

package vt

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	fwCoreFoundation = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	fwCoreMedia      = "/System/Library/Frameworks/CoreMedia.framework/CoreMedia"
	fwCoreVideo      = "/System/Library/Frameworks/CoreVideo.framework/CoreVideo"
	fwVideoToolbox   = "/System/Library/Frameworks/VideoToolbox.framework/VideoToolbox"
)

// cmTime is CMTime.
type cmTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

const cmTimeValid = 1

func timeOf(ns int64) cmTime {
	return cmTime{Value: ns, Timescale: 1_000_000_000, Flags: cmTimeValid}
}

// decompressionCallbackRecord is VTDecompressionOutputCallbackRecord.
type decompressionCallbackRecord struct {
	callback uintptr
	refcon   uintptr
}

var (
	// CoreFoundation
	cfRelease                 func(uintptr)
	cfRetain                  func(uintptr) uintptr
	cfNumberCreate            func(alloc uintptr, typ int, value unsafe.Pointer) uintptr
	cfDictionaryCreateMutable func(alloc uintptr, capacity int, keyCB, valueCB uintptr) uintptr
	cfDictionarySetValue      func(d, k, v uintptr)
	cfDictionaryGetValue      func(d, k uintptr) uintptr
	cfArrayGetCount           func(a uintptr) int
	cfArrayGetValueAtIndex    func(a uintptr, i int) uintptr
	cfBooleanGetValue         func(b uintptr) bool

	// CoreMedia
	cmVideoFormatDescriptionCreateFromH264ParameterSets func(alloc, count uintptr, ptrs, sizes unsafe.Pointer, nalLen int32, out *uintptr) int32
	cmVideoFormatDescriptionCreateFromHEVCParameterSets func(alloc, count uintptr, ptrs, sizes unsafe.Pointer, nalLen int32, ext uintptr, out *uintptr) int32
	cmVideoFormatDescriptionGetH264ParameterSetAtIndex  func(fd, idx uintptr, ptr, size, count *uintptr, nalLen *int32) int32
	cmBlockBufferCreateWithMemoryBlock                  func(alloc, mem, blockLen, blockAlloc, custom, offset, dataLen uintptr, flags uint32, out *uintptr) int32
	cmBlockBufferReplaceDataBytes                       func(src unsafe.Pointer, bb, offset, length uintptr) int32
	cmBlockBufferGetDataLength                          func(bb uintptr) uintptr
	cmBlockBufferCopyDataBytes                          func(bb, offset, length uintptr, dst unsafe.Pointer) int32
	cmSampleBufferCreateReady                           func(alloc, bb, fd uintptr, numSamples, numTiming int, timing uintptr, numSizes int, sizes unsafe.Pointer, out *uintptr) int32
	cmSampleBufferGetDataBuffer                         func(sb uintptr) uintptr
	cmSampleBufferGetFormatDescription                  func(sb uintptr) uintptr
	cmSampleBufferGetSampleAttachmentsArray             func(sb uintptr, create bool) uintptr
	cmSampleBufferGetPresentationTimeStamp              func(sb uintptr) cmTime

	// CoreVideo
	cvPixelBufferLockBaseAddress       func(pb uintptr, flags uint64) int32
	cvPixelBufferUnlockBaseAddress     func(pb uintptr, flags uint64) int32
	cvPixelBufferGetWidth              func(pb uintptr) uintptr
	cvPixelBufferGetHeight             func(pb uintptr) uintptr
	cvPixelBufferGetPixelFormatType    func(pb uintptr) uint32
	cvPixelBufferGetPlaneCount         func(pb uintptr) uintptr
	cvPixelBufferGetBaseAddressOfPlane func(pb, plane uintptr) uintptr
	cvPixelBufferGetBytesPerRowOfPlane func(pb, plane uintptr) uintptr
	cvPixelBufferGetHeightOfPlane      func(pb, plane uintptr) uintptr
	cvPixelBufferGetWidthOfPlane       func(pb, plane uintptr) uintptr
	cvPixelBufferCreate                func(alloc, w, h uintptr, format uint32, attrs uintptr, out *uintptr) int32
	cvPixelBufferPoolCreatePixelBuffer func(alloc, pool uintptr, out *uintptr) int32

	// VideoToolbox
	vtDecompressionSessionCreate                     func(alloc, fd, spec, attrs uintptr, cb *decompressionCallbackRecord, out *uintptr) int32
	vtDecompressionSessionDecodeFrame                func(s, sb uintptr, flags uint32, refcon uintptr, info *uint32) int32
	vtDecompressionSessionWaitForAsynchronousFrames  func(s uintptr) int32
	vtDecompressionSessionCanAcceptFormatDescription func(s, fd uintptr) bool
	vtDecompressionSessionInvalidate                 func(s uintptr)
	vtCompressionSessionCreate                       func(alloc uintptr, w, h int32, codec uint32, spec, srcAttrs, compAlloc, cb, refcon uintptr, out *uintptr) int32
	vtCompressionSessionPrepareToEncodeFrames        func(s uintptr) int32
	vtCompressionSessionEncodeFrame                  func(s, pb uintptr, pts, dur cmTime, props, refcon uintptr, info *uint32) int32
	vtCompressionSessionCompleteFrames               func(s uintptr, until cmTime) int32
	vtCompressionSessionInvalidate                   func(s uintptr)
	vtCompressionSessionGetPixelBufferPool           func(s uintptr) uintptr
	vtSessionSetProperty                             func(s, key, value uintptr) int32
	vtSessionCopyProperty                            func(s, key, alloc uintptr, out *uintptr) int32
	vtIsHardwareDecodeSupported                      func(codec uint32) bool // macOS 10.13+
	vtRegisterSupplementalVideoDecoderIfAvailable    func(codec uint32)      // macOS 11+

	// Constants (CFStringRef / CFBooleanRef values, callback struct addresses).
	kCFBooleanTrue, kCFBooleanFalse                                     uintptr
	kCFTypeDictionaryKeyCallBacks, kCFTypeDictionaryValueCallBacks      uintptr
	kCVPixelBufferPixelFormatTypeKey, kCVPixelBufferWidthKey            uintptr
	kCVPixelBufferHeightKey                                             uintptr
	kCMSampleAttachmentKey_NotSync                                      uintptr
	kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder  uintptr
	kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder uintptr
	kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder    uintptr
	kVTDecompressionPropertyKey_RealTime                                uintptr
	kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder  uintptr
	kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder uintptr
	kVTVideoEncoderSpecification_EnableLowLatencyRateControl            uintptr
	kVTCompressionPropertyKey_RealTime                                  uintptr
	kVTCompressionPropertyKey_ProfileLevel                              uintptr
	kVTCompressionPropertyKey_AllowFrameReordering                      uintptr
	kVTCompressionPropertyKey_AverageBitRate                            uintptr
	kVTCompressionPropertyKey_ExpectedFrameRate                         uintptr
	kVTCompressionPropertyKey_MaxKeyFrameInterval                       uintptr
	kVTCompressionPropertyKey_MaxH264SliceBytes                         uintptr
	kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder      uintptr
	kVTProfileLevel_H264_Baseline_AutoLevel                             uintptr
	kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel                  uintptr
	kVTEncodeFrameOptionKey_ForceKeyFrame                               uintptr

	decodeCallback, encodeCallback uintptr

	loadOnce sync.Once
	loadErr  error
)

// ErrUnavailable reports that VideoToolbox could not be loaded.
var ErrUnavailable = errors.New("vt: VideoToolbox unavailable")

// Load binds the frameworks once. A missing required symbol is an error,
// never a panic.
func Load() error {
	loadOnce.Do(func() { loadErr = load() })
	return loadErr
}

func load() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrUnavailable, r)
		}
	}()
	libs := map[string]uintptr{}
	for _, p := range []string{fwCoreFoundation, fwCoreMedia, fwCoreVideo, fwVideoToolbox} {
		h, err := purego.Dlopen(p, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			return fmt.Errorf("%w: dlopen %s: %v", ErrUnavailable, p, err)
		}
		libs[p] = h
	}
	var firstErr error
	sym := func(lib, name string) uintptr {
		p, err := purego.Dlsym(libs[lib], name)
		if err != nil {
			return 0
		}
		return p
	}
	bind := func(fptr any, lib, name string) {
		p := sym(lib, name)
		if p == 0 {
			if firstErr == nil {
				firstErr = fmt.Errorf("%w: missing symbol %s", ErrUnavailable, name)
			}
			return
		}
		purego.RegisterFunc(fptr, p)
	}
	optBind := func(fptr any, lib, name string) {
		if p := sym(lib, name); p != 0 {
			purego.RegisterFunc(fptr, p)
		}
	}
	// deref reads a global CF object pointer; addr returns the symbol
	// address itself (for structs such as the dictionary callbacks).
	deref := func(lib, name string, required bool) uintptr {
		p := sym(lib, name)
		if p == 0 {
			if required && firstErr == nil {
				firstErr = fmt.Errorf("%w: missing symbol %s", ErrUnavailable, name)
			}
			return 0
		}
		return **(**uintptr)(unsafe.Pointer(&p))
	}
	addr := func(lib, name string) uintptr {
		p := sym(lib, name)
		if p == 0 && firstErr == nil {
			firstErr = fmt.Errorf("%w: missing symbol %s", ErrUnavailable, name)
		}
		return p
	}

	cf, cm, cv, vt := fwCoreFoundation, fwCoreMedia, fwCoreVideo, fwVideoToolbox
	bind(&cfRelease, cf, "CFRelease")
	bind(&cfRetain, cf, "CFRetain")
	bind(&cfNumberCreate, cf, "CFNumberCreate")
	bind(&cfDictionaryCreateMutable, cf, "CFDictionaryCreateMutable")
	bind(&cfDictionarySetValue, cf, "CFDictionarySetValue")
	bind(&cfDictionaryGetValue, cf, "CFDictionaryGetValue")
	bind(&cfArrayGetCount, cf, "CFArrayGetCount")
	bind(&cfArrayGetValueAtIndex, cf, "CFArrayGetValueAtIndex")
	bind(&cfBooleanGetValue, cf, "CFBooleanGetValue")
	kCFBooleanTrue = deref(cf, "kCFBooleanTrue", true)
	kCFBooleanFalse = deref(cf, "kCFBooleanFalse", true)
	kCFTypeDictionaryKeyCallBacks = addr(cf, "kCFTypeDictionaryKeyCallBacks")
	kCFTypeDictionaryValueCallBacks = addr(cf, "kCFTypeDictionaryValueCallBacks")

	bind(&cmVideoFormatDescriptionCreateFromH264ParameterSets, cm, "CMVideoFormatDescriptionCreateFromH264ParameterSets")
	optBind(&cmVideoFormatDescriptionCreateFromHEVCParameterSets, cm, "CMVideoFormatDescriptionCreateFromHEVCParameterSets")
	bind(&cmVideoFormatDescriptionGetH264ParameterSetAtIndex, cm, "CMVideoFormatDescriptionGetH264ParameterSetAtIndex")
	bind(&cmBlockBufferCreateWithMemoryBlock, cm, "CMBlockBufferCreateWithMemoryBlock")
	bind(&cmBlockBufferReplaceDataBytes, cm, "CMBlockBufferReplaceDataBytes")
	bind(&cmBlockBufferGetDataLength, cm, "CMBlockBufferGetDataLength")
	bind(&cmBlockBufferCopyDataBytes, cm, "CMBlockBufferCopyDataBytes")
	bind(&cmSampleBufferCreateReady, cm, "CMSampleBufferCreateReady")
	bind(&cmSampleBufferGetDataBuffer, cm, "CMSampleBufferGetDataBuffer")
	bind(&cmSampleBufferGetFormatDescription, cm, "CMSampleBufferGetFormatDescription")
	bind(&cmSampleBufferGetSampleAttachmentsArray, cm, "CMSampleBufferGetSampleAttachmentsArray")
	bind(&cmSampleBufferGetPresentationTimeStamp, cm, "CMSampleBufferGetPresentationTimeStamp")
	kCMSampleAttachmentKey_NotSync = deref(cm, "kCMSampleAttachmentKey_NotSync", true)

	bind(&cvPixelBufferLockBaseAddress, cv, "CVPixelBufferLockBaseAddress")
	bind(&cvPixelBufferUnlockBaseAddress, cv, "CVPixelBufferUnlockBaseAddress")
	bind(&cvPixelBufferGetWidth, cv, "CVPixelBufferGetWidth")
	bind(&cvPixelBufferGetHeight, cv, "CVPixelBufferGetHeight")
	bind(&cvPixelBufferGetPixelFormatType, cv, "CVPixelBufferGetPixelFormatType")
	bind(&cvPixelBufferGetPlaneCount, cv, "CVPixelBufferGetPlaneCount")
	bind(&cvPixelBufferGetBaseAddressOfPlane, cv, "CVPixelBufferGetBaseAddressOfPlane")
	bind(&cvPixelBufferGetBytesPerRowOfPlane, cv, "CVPixelBufferGetBytesPerRowOfPlane")
	bind(&cvPixelBufferGetHeightOfPlane, cv, "CVPixelBufferGetHeightOfPlane")
	bind(&cvPixelBufferGetWidthOfPlane, cv, "CVPixelBufferGetWidthOfPlane")
	bind(&cvPixelBufferCreate, cv, "CVPixelBufferCreate")
	bind(&cvPixelBufferPoolCreatePixelBuffer, cv, "CVPixelBufferPoolCreatePixelBuffer")
	kCVPixelBufferPixelFormatTypeKey = deref(cv, "kCVPixelBufferPixelFormatTypeKey", true)
	kCVPixelBufferWidthKey = deref(cv, "kCVPixelBufferWidthKey", true)
	kCVPixelBufferHeightKey = deref(cv, "kCVPixelBufferHeightKey", true)

	bind(&vtDecompressionSessionCreate, vt, "VTDecompressionSessionCreate")
	bind(&vtDecompressionSessionDecodeFrame, vt, "VTDecompressionSessionDecodeFrame")
	bind(&vtDecompressionSessionWaitForAsynchronousFrames, vt, "VTDecompressionSessionWaitForAsynchronousFrames")
	bind(&vtDecompressionSessionCanAcceptFormatDescription, vt, "VTDecompressionSessionCanAcceptFormatDescription")
	bind(&vtDecompressionSessionInvalidate, vt, "VTDecompressionSessionInvalidate")
	bind(&vtCompressionSessionCreate, vt, "VTCompressionSessionCreate")
	bind(&vtCompressionSessionPrepareToEncodeFrames, vt, "VTCompressionSessionPrepareToEncodeFrames")
	bind(&vtCompressionSessionEncodeFrame, vt, "VTCompressionSessionEncodeFrame")
	bind(&vtCompressionSessionCompleteFrames, vt, "VTCompressionSessionCompleteFrames")
	bind(&vtCompressionSessionInvalidate, vt, "VTCompressionSessionInvalidate")
	bind(&vtCompressionSessionGetPixelBufferPool, vt, "VTCompressionSessionGetPixelBufferPool")
	bind(&vtSessionSetProperty, vt, "VTSessionSetProperty")
	bind(&vtSessionCopyProperty, vt, "VTSessionCopyProperty")
	optBind(&vtIsHardwareDecodeSupported, vt, "VTIsHardwareDecodeSupported")
	optBind(&vtRegisterSupplementalVideoDecoderIfAvailable, vt, "VTRegisterSupplementalVideoDecoderIfAvailable")

	kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder = deref(vt, "kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder", true)
	kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder = deref(vt, "kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder", true)
	kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder = deref(vt, "kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder", false)
	kVTDecompressionPropertyKey_RealTime = deref(vt, "kVTDecompressionPropertyKey_RealTime", false)
	kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder = deref(vt, "kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder", true)
	kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder = deref(vt, "kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder", true)
	kVTVideoEncoderSpecification_EnableLowLatencyRateControl = deref(vt, "kVTVideoEncoderSpecification_EnableLowLatencyRateControl", false)
	kVTCompressionPropertyKey_RealTime = deref(vt, "kVTCompressionPropertyKey_RealTime", true)
	kVTCompressionPropertyKey_ProfileLevel = deref(vt, "kVTCompressionPropertyKey_ProfileLevel", true)
	kVTCompressionPropertyKey_AllowFrameReordering = deref(vt, "kVTCompressionPropertyKey_AllowFrameReordering", true)
	kVTCompressionPropertyKey_AverageBitRate = deref(vt, "kVTCompressionPropertyKey_AverageBitRate", true)
	kVTCompressionPropertyKey_ExpectedFrameRate = deref(vt, "kVTCompressionPropertyKey_ExpectedFrameRate", true)
	kVTCompressionPropertyKey_MaxKeyFrameInterval = deref(vt, "kVTCompressionPropertyKey_MaxKeyFrameInterval", true)
	kVTCompressionPropertyKey_MaxH264SliceBytes = deref(vt, "kVTCompressionPropertyKey_MaxH264SliceBytes", false)
	kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder = deref(vt, "kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder", false)
	kVTProfileLevel_H264_Baseline_AutoLevel = deref(vt, "kVTProfileLevel_H264_Baseline_AutoLevel", true)
	kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel = deref(vt, "kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel", false)
	kVTEncodeFrameOptionKey_ForceKeyFrame = deref(vt, "kVTEncodeFrameOptionKey_ForceKeyFrame", true)
	if firstErr != nil {
		return firstErr
	}
	decodeCallback = purego.NewCallback(onDecoded)
	encodeCallback = purego.NewCallback(onEncoded)
	return nil
}

// --- CoreFoundation helpers ------------------------------------------------

const (
	cfNumberSInt32 = 3
	cfNumberSInt64 = 4
	cfNumberDouble = 13
)

func cfInt(v int32) uintptr { return cfNumberCreate(0, cfNumberSInt32, unsafe.Pointer(&v)) }

func cfFloat(v float64) uintptr { return cfNumberCreate(0, cfNumberDouble, unsafe.Pointer(&v)) }

func cfBool(b bool) uintptr {
	if b {
		return kCFBooleanTrue
	}
	return kCFBooleanFalse
}

// dict builds a CFMutableDictionary from key/value pairs; values that are
// CF objects created for it (owned) are released after insertion.
type dict struct{ d uintptr }

func newDict() dict {
	return dict{cfDictionaryCreateMutable(0, 0, kCFTypeDictionaryKeyCallBacks, kCFTypeDictionaryValueCallBacks)}
}

func (d dict) set(k, v uintptr) dict {
	if d.d != 0 && k != 0 && v != 0 {
		cfDictionarySetValue(d.d, k, v)
	}
	return d
}

// setOwned sets and releases v (the dictionary retains it).
func (d dict) setOwned(k, v uintptr) dict {
	d.set(k, v)
	if v != 0 {
		cfRelease(v)
	}
	return d
}

func (d dict) release() {
	if d.d != 0 {
		cfRelease(d.d)
	}
}

func release(o uintptr) {
	if o != 0 {
		cfRelease(o)
	}
}

// Status is an OSStatus error.
type Status int32

func (s Status) Error() string {
	switch s {
	case -12902:
		return "vt: invalid parameter (-12902)"
	case -12903:
		return "vt: invalid session (-12903)"
	case -12906:
		return "vt: could not find video decoder (-12906)"
	case -12908:
		return "vt: could not find video encoder (-12908)"
	case -12909:
		return "vt: bad data (-12909)"
	case -12910:
		return "vt: video decoder unsupported data format (-12910)"
	case -12911:
		return "vt: video decoder malfunction (-12911)"
	case -12912:
		return "vt: video encoder malfunction (-12912)"
	case -12913:
		return "vt: video decoder not available now (-12913)"
	case -12915:
		return "vt: video encoder not available now (-12915)"
	case -12916:
		return "vt: format description change not supported (-12916)"
	case -17690:
		return "vt: video decoder needs reset (-17690)"
	}
	return fmt.Sprintf("vt: OSStatus %d", int32(s))
}

func status(s int32) error {
	if s == 0 {
		return nil
	}
	return Status(s)
}

// Codec is a CoreMedia video codec type (FourCC).
type Codec uint32

const (
	H264 Codec = 'a'<<24 | 'v'<<16 | 'c'<<8 | '1'
	HEVC Codec = 'h'<<24 | 'v'<<16 | 'c'<<8 | '1'
	VP9  Codec = 'v'<<24 | 'p'<<16 | '0'<<8 | '9'
	AV1  Codec = 'a'<<24 | 'v'<<16 | '0'<<8 | '1'
)

// HardwareDecodeSupported reports whether the system has a hardware
// decoder for c (false before macOS 10.13 or when VideoToolbox is
// unavailable). VP9 needs the supplemental decoder registered first.
func HardwareDecodeSupported(c Codec) bool {
	if Load() != nil || vtIsHardwareDecodeSupported == nil {
		return false
	}
	if c == VP9 && vtRegisterSupplementalVideoDecoderIfAvailable != nil {
		vtRegisterSupplementalVideoDecoderIfAvailable(uint32(c))
	}
	return vtIsHardwareDecodeSupported(uint32(c))
}

// HEVCSupported reports whether the HEVC format description constructor
// exists (macOS 10.13+).
func HEVCSupported() bool {
	return Load() == nil && cmVideoFormatDescriptionCreateFromHEVCParameterSets != nil
}

// handles maps the refcon passed to VideoToolbox to the Go session (no Go
// pointers cross into C).
var (
	handleMu   sync.Mutex
	handleNext uintptr
	handles    = map[uintptr]any{}
)

func newHandle(v any) uintptr {
	handleMu.Lock()
	defer handleMu.Unlock()
	handleNext++
	handles[handleNext] = v
	return handleNext
}

func lookupHandle(h uintptr) any {
	handleMu.Lock()
	defer handleMu.Unlock()
	return handles[h]
}

func dropHandle(h uintptr) {
	handleMu.Lock()
	defer handleMu.Unlock()
	delete(handles, h)
}
