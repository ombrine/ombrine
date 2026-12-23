package darwin

// GOOS-independent parts of the macOS capture backend (cameras through
// AVFoundation, microphones through an AudioQueue input, screens through
// ScreenCaptureKit): FourCC and pixel-format tables, C struct layouts
// (CMTime, AudioStreamBasicDescription, AudioObjectPropertyAddress,
// Objective-C block literals), OS error-code mapping, device-id parsing,
// camera format selection, CVPixelBuffer plane bounds checks and the
// bounded capture ring. Everything here is unit-tested on any OS
// (capture_portable_test.go); the darwin files only do the OS calls.

import (
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
)

// ---------------------------------------------------------------- FourCC

// fourCC packs a four-character code ('420v') the way the C literal does
// (first character in the most significant byte).
func fourCC(s string) uint32 {
	var v uint32
	for i := 0; i < 4; i++ {
		var c byte = ' '
		if i < len(s) {
			c = s[i]
		}
		v = v<<8 | uint32(c)
	}
	return v
}

// fourCCString renders a code as its four characters when printable, else
// as hex.
func fourCCString(v uint32) string {
	b := [4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return fmt.Sprintf("0x%08x", v)
		}
	}
	return string(b[:])
}

// CoreVideo pixel formats and CoreMedia codec types seen on cameras.
var (
	cvPix420v  = fourCC("420v") // kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
	cvPix420f  = fourCC("420f") // kCVPixelFormatType_420YpCbCr8BiPlanarFullRange
	cvPix2vuy  = fourCC("2vuy") // kCVPixelFormatType_422YpCbCr8 (UYVY)
	cvPixYuvs  = fourCC("yuvs") // kCVPixelFormatType_422YpCbCr8_yuvs (YUY2)
	cvPixBGRA  = fourCC("BGRA") // kCVPixelFormatType_32BGRA
	cvPixY420  = fourCC("y420") // kCVPixelFormatType_420YpCbCr8Planar (I420)
	cmCodecJPG = fourCC("jpeg") // kCMVideoCodecType_JPEG
	cmCodecDMB = fourCC("dmb1") // kCMVideoCodecType_JPEG_OpenDML (USB MJPEG)
)

// pixFromFourCC maps a CVPixelBuffer pixel format (or a camera media
// subtype) to the ptypes layout of its memory. 420f is NV12 in full
// range: the layout is the same, and video-range NV12 is what the
// backend requests (AVFoundation converts).
func pixFromFourCC(v uint32) ptypes.PixelFormat {
	switch v {
	case cvPix420v, cvPix420f:
		return ptypes.PixNV12
	case cvPix2vuy:
		return ptypes.PixUYVY
	case cvPixYuvs:
		return ptypes.PixYUY2
	case cvPixBGRA:
		return ptypes.PixBGRA
	case cvPixY420:
		return ptypes.PixI420
	case cmCodecJPG, cmCodecDMB:
		return ptypes.PixMJPEG
	}
	return ptypes.PixUnknown
}

// nativeRank orders camera media subtypes by how cheaply AVFoundation
// turns them into NV12 (lower is better): MJPEG needs a decode.
func nativeRank(sub uint32) int {
	switch sub {
	case cvPix420v:
		return 0
	case cvPix420f:
		return 1
	case cvPix2vuy, cvPixYuvs:
		return 2
	case cvPixBGRA, cvPixY420:
		return 3
	case cmCodecDMB, cmCodecJPG:
		return 5
	}
	return 4
}

// outputPixel picks the pixel format requested from
// AVCaptureVideoDataOutput: NV12 when the output offers it (it always
// does on macOS), else the camera's native format if the backend can
// deliver it, else UYVY/YUY2/BGRA. available nil means unknown (420v).
func outputPixel(native uint32, available []uint32) uint32 {
	if available == nil {
		return cvPix420v
	}
	prefs := []uint32{cvPix420v, native, cvPix2vuy, cvPixYuvs, cvPixBGRA}
	for _, p := range prefs {
		if pixFromFourCC(p) == ptypes.PixUnknown || pixFromFourCC(p) == ptypes.PixMJPEG {
			continue
		}
		if slices.Contains(available, p) {
			return p
		}
	}
	return 0
}

// ---------------------------------------------------------------- C layouts

// cmTime is CMTime (24 bytes).
type cmTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

const cmTimeFlagsValid = 1

// seconds converts a valid, finite CMTime.
func (t cmTime) seconds() (float64, bool) {
	if t.Flags&cmTimeFlagsValid == 0 || t.Flags&^uint32(cmTimeFlagsValid|2) != 0 || t.Timescale <= 0 {
		return 0, false
	}
	return float64(t.Value) / float64(t.Timescale), true
}

// frameInterval returns the CMTime of one frame at fps (1/fps seconds,
// microsecond timescale), clamped to [1, MaxVideoFPS] frames a second.
func frameInterval(fps float64) cmTime {
	if !(fps >= 1) {
		fps = 1
	}
	fps = math.Min(fps, ptypes.MaxVideoFPS)
	return cmTime{Value: int64(math.Round(1e6 / fps)), Timescale: 1e6, Flags: cmTimeFlagsValid}
}

// cmVideoDimensions is CMVideoDimensions (8 bytes).
type cmVideoDimensions struct{ Width, Height int32 }

// lpcmFormat is AudioStreamBasicDescription (40 bytes).
type lpcmFormat struct {
	SampleRate       float64
	FormatID         uint32
	FormatFlags      uint32
	BytesPerPacket   uint32
	FramesPerPacket  uint32
	BytesPerFrame    uint32
	ChannelsPerFrame uint32
	BitsPerChannel   uint32
	Reserved         uint32
}

// floatFormat describes interleaved, packed float32 PCM.
func floatFormat(rate, channels int) lpcmFormat {
	return lpcmFormat{
		SampleRate:       float64(rate),
		FormatID:         fourCC("lpcm"),
		FormatFlags:      1<<0 | 1<<3, // kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked
		BytesPerPacket:   uint32(4 * channels),
		FramesPerPacket:  1,
		BytesPerFrame:    uint32(4 * channels),
		ChannelsPerFrame: uint32(channels),
		BitsPerChannel:   32,
	}
}

// aoPropAddr is AudioObjectPropertyAddress (12 bytes).
type aoPropAddr struct{ Selector, Scope, Element uint32 }

// CoreAudio object ids, selectors and scopes.
const kAudioObjectSystemObject = 1

var (
	kAudioHardwarePropertyDevices              = fourCC("dev#")
	kAudioHardwarePropertyDefaultInputDevice   = fourCC("dIn ")
	kAudioHardwarePropertyDefaultOutputDevice  = fourCC("dOut")
	kAudioHardwarePropertyTranslateUIDToDevice = fourCC("uidd")
	kAudioDevicePropertyStreamConfiguration    = fourCC("slay")
	kAudioDevicePropertyDeviceUID              = fourCC("uid ")
	kAudioDevicePropertyModelUID               = fourCC("muid")
	kAudioDevicePropertyNominalSampleRate      = fourCC("nsrt")
	kAudioDevicePropertyDeviceIsAlive          = fourCC("livn")
	kAudioObjectPropertyName                   = fourCC("lnam")
	kAudioObjectPropertyScopeGlobal            = fourCC("glob")
	kAudioObjectPropertyScopeInput             = fourCC("inpt")
	kAudioObjectPropertyScopeOutput            = fourCC("outp")
	kAudioQueuePropertyCurrentDevice           = fourCC("aqcd")
	kAudioQueuePropertyIsRunning               = fourCC("aqrn")
)

const kAudioObjectPropertyElementMain = 0

// maxBufferListBytes bounds an AudioBufferList read from CoreAudio.
const maxBufferListBytes = 64 << 10

// bufferListChannels sums mNumberChannels over the AudioBuffers of an
// AudioBufferList (64-bit layout: UInt32 count, 4 bytes padding, then
// 16-byte {UInt32 channels, UInt32 size, void *data} entries). The bytes
// come from the OS: the count is checked against the length, the sum is
// bounded.
func bufferListChannels(b []byte) (int, bool) {
	if len(b) < 8 || len(b) > maxBufferListBytes {
		return 0, false
	}
	n := int(le32(b))
	if n < 0 || n > (len(b)-8)/16 {
		return 0, false
	}
	total := 0
	for i := 0; i < n; i++ {
		c := int(le32(b[8+16*i:]))
		if c < 0 || c > 1024 {
			return 0, false
		}
		total += c
	}
	return total, true
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

// blockLiteral is an Objective-C block (Block_literal_1) with one
// captured word: the key of the Go function in the block registry.
type blockLiteral struct {
	isa        uintptr
	flags      int32
	reserved   int32
	invoke     uintptr
	descriptor uintptr
	id         uintptr
}

// blockDescriptor is Block_descriptor_1 with the copy/dispose helpers and
// the signature (BLOCK_HAS_COPY_DISPOSE | BLOCK_HAS_SIGNATURE).
type blockDescriptor struct {
	reserved  uintptr
	size      uintptr
	copy      uintptr
	dispose   uintptr
	signature uintptr
}

const (
	blockHasCopyDispose = 1 << 25
	blockHasSignature   = 1 << 30
	blockIDOffset       = 32 // offset of blockLiteral.id
)

// ---------------------------------------------------------------- errors

// AudioQueue / CoreAudio OSStatus values the capture code maps.
const (
	aqeCannotStart      = -66681 // kAudioQueueErr_CannotStart
	aqeInvalidDevice    = -66680 // kAudioQueueErr_InvalidDevice
	aqePermissions      = -66676 // kAudioQueueErr_Permissions
	aqeQueueInvalidated = -66671 // kAudioQueueErr_QueueInvalidated
	aqeEnqueueInReset   = -66632 // kAudioQueueErr_EnqueueDuringReset
)

var (
	osFmtUnsupported = int32(fourCC("fmt?")) // kAudioFormatUnsupportedDataFormatError
	osBadDevice      = int32(fourCC("!dev")) // kAudioHardwareBadDeviceError
	osHogged         = int32(fourCC("!hog")) // kAudioDevicePermissionsError
	osNotRunning     = int32(fourCC("stop")) // kAudioHardwareNotRunningError
)

// captureStatusError is a failed CoreAudio/AudioQueue call.
type captureStatusError struct {
	op     string
	status int32
}

func (e *captureStatusError) Error() string {
	return fmt.Sprintf("darwin capture: %s: OSStatus %s (%d)", e.op, fourCCString(uint32(e.status)), e.status)
}

// statusError maps a failed OSStatus to the capture error a caller sees,
// joined with the detail.
func statusError(op string, st int32) error {
	e := &captureStatusError{op, st}
	var kind error
	switch st {
	case aqeInvalidDevice, osBadDevice:
		kind = ptypes.ErrDeviceNotFound
	case aqePermissions:
		kind = ptypes.ErrCaptureDenied
	case aqeCannotStart, osHogged:
		kind = ptypes.ErrDeviceBusy
	case osFmtUnsupported:
		kind = ptypes.ErrCaptureFormat
	default:
		kind = ptypes.ErrDeviceLost
	}
	return errors.Join(kind, e)
}

// AVFoundation error codes (AVError.h).
const (
	averrSessionNotRunning      = -11803
	averrDeviceAlreadyUsed      = -11804
	averrDeviceWasDisconnected  = -11808
	averrMediaChanged           = -11809
	averrDeviceNotConnected     = -11814
	averrDeviceInUseByOtherApp  = -11815
	averrDeviceLockedByOther    = -11817
	averrSessionWasInterrupted  = -11818
	averrNotAuthorized          = -11852
	averrNoDataCaptured         = -11805
	averrOutOfMemory            = -11801
	averrUnknown                = -11800
	averrFormatUnsupported      = -11821 // AVErrorFormatUnsupported
	averrSessionHardwareCost    = -11866 // AVErrorSessionHardwareCostOverage (iOS)
	averrDeviceNotAvailableBack = -11822 // AVErrorDeviceIsNotAvailableInBackground (iOS)
)

// avError maps an AVFoundation NSError code; open says whether the error
// came from opening (NotFound) or from a running session (Lost).
func avError(code int64, open bool) error {
	switch code {
	case averrNotAuthorized:
		return ptypes.ErrCaptureDenied
	case averrDeviceAlreadyUsed, averrDeviceInUseByOtherApp, averrDeviceLockedByOther,
		averrSessionHardwareCost, averrDeviceNotAvailableBack, averrSessionWasInterrupted:
		return ptypes.ErrDeviceBusy
	case averrFormatUnsupported:
		return ptypes.ErrCaptureFormat
	case averrDeviceNotConnected, averrDeviceWasDisconnected:
		if open {
			return ptypes.ErrDeviceNotFound
		}
		return ptypes.ErrDeviceLost
	}
	if open {
		return ptypes.ErrDeviceBusy
	}
	return ptypes.ErrDeviceLost
}

// ScreenCaptureKit error codes (SCError.h, domain SCStreamErrorDomain).
const (
	scerrUserDeclined        = -3801
	scerrFailedToStart       = -3802
	scerrMissingEntitlements = -3803
	scerrNoWindowList        = -3813
	scerrNoDisplayList       = -3814
	scerrNoCaptureSource     = -3815
	scerrUserStopped         = -3817
)

// sckError maps a ScreenCaptureKit NSError code.
func sckError(code int64, open bool) error {
	switch code {
	case scerrUserDeclined, scerrMissingEntitlements:
		return ptypes.ErrCaptureDenied
	case scerrNoCaptureSource, scerrNoWindowList, scerrNoDisplayList:
		if open {
			return ptypes.ErrDeviceNotFound
		}
		return ptypes.ErrDeviceLost
	case scerrFailedToStart:
		if open {
			return ptypes.ErrDeviceBusy
		}
	}
	if open {
		return ptypes.ErrDeviceBusy
	}
	return ptypes.ErrDeviceLost
}

// AVAuthorizationStatus values.
const (
	avAuthNotDetermined = 0
	avAuthRestricted    = 1
	avAuthDenied        = 2
	avAuthAuthorized    = 3
)

// tccDecision interprets +[AVCaptureDevice authorizationStatusForMediaType:]:
// done with err (nil = allowed) or ask (the request API must run).
func tccDecision(status int64) (err error, ask bool) {
	switch status {
	case avAuthAuthorized:
		return nil, false
	case avAuthNotDetermined:
		return nil, true
	}
	return ptypes.ErrCaptureDenied, false // restricted, denied, unknown values
}

// ---------------------------------------------------------------- ids

// Device and source id prefixes.
const (
	idCoreAudio  = "coreaudio:"
	idAVF        = "avf:"
	idSCKDisplay = "sck:display:"
	idSCKWindow  = "sck:window:"
	maxNativeID  = 1024 // bytes of an OS device UID
)

// nativeID strips prefix from id and checks the rest is a plausible OS
// UID (non-empty, bounded, no NUL).
func nativeID(id, prefix string) (string, bool) {
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok || rest == "" || len(rest) > maxNativeID || strings.IndexByte(rest, 0) >= 0 {
		return "", false
	}
	return rest, true
}

// parseSourceID splits a ScreenCaptureKit source id into its kind and
// CGDirectDisplayID / CGWindowID.
func parseSourceID(id string) (ptypes.DisplayKind, uint32, bool) {
	kind := ptypes.DisplayMonitor
	rest, ok := strings.CutPrefix(id, idSCKDisplay)
	if !ok {
		kind = ptypes.DisplayWindow
		if rest, ok = strings.CutPrefix(id, idSCKWindow); !ok {
			return 0, 0, false
		}
	}
	if rest == "" || len(rest) > 10 {
		return 0, 0, false
	}
	var v uint64
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c < '0' || c > '9' {
			return 0, 0, false
		}
		v = v*10 + uint64(c-'0')
	}
	if v > math.MaxUint32 {
		return 0, 0, false
	}
	return kind, uint32(v), true
}

func sourceID(kind ptypes.DisplayKind, n uint32) string {
	if kind == ptypes.DisplayWindow {
		return fmt.Sprintf("%s%d", idSCKWindow, n)
	}
	return fmt.Sprintf("%s%d", idSCKDisplay, n)
}

// orderDevices sorts a device list for Devices(): audio inputs, cameras,
// audio outputs, the default of each kind first, at most
// MaxCaptureDevices per kind, labels bounded.
func orderDevices(devs []ptypes.DeviceInfo) []ptypes.DeviceInfo {
	rank := func(k ptypes.DeviceKind) int {
		switch k {
		case ptypes.AudioInput:
			return 0
		case ptypes.VideoInput:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(devs, func(a, b ptypes.DeviceInfo) int {
		if ra, rb := rank(a.Kind), rank(b.Kind); ra != rb {
			return ra - rb
		}
		if a.Default != b.Default {
			if a.Default {
				return -1
			}
			return 1
		}
		return 0
	})
	out := devs[:0]
	count := map[ptypes.DeviceKind]int{}
	defSeen := map[ptypes.DeviceKind]bool{}
	for _, d := range devs {
		if count[d.Kind] >= ptypes.MaxCaptureDevices {
			continue
		}
		if d.Default {
			if defSeen[d.Kind] {
				d.Default = false
			}
			defSeen[d.Kind] = true
		}
		count[d.Kind]++
		d.Label = ptypes.TruncateLabel(d.Label)
		out = append(out, d)
	}
	return out
}

// ---------------------------------------------------------------- cameras

// camFormat is one AVCaptureDeviceFormat as read from the OS.
type camFormat struct {
	sub    uint32    // media subtype FourCC
	w, h   int       // CMVideoFormatDescriptionGetDimensions
	maxFPS []float64 // maxFrameRate of each videoSupportedFrameRateRanges entry
}

// maxCamFormats bounds the device formats inspected per camera.
const maxCamFormats = 1024

// validCamFPS reports whether an OS frame rate is usable.
func validCamFPS(f float64) bool { return f >= 0.5 && f <= ptypes.MaxVideoFPS }

// cameraFormats lists what a camera delivers through the backend: one
// entry per (size, maximum frame rate), all NV12 (AVFoundation converts
// every native format; delivered frames carry the real layout),
// deduplicated and bounded.
func cameraFormats(fs []camFormat, pix ptypes.PixelFormat) []ptypes.VideoFormat {
	var out []ptypes.VideoFormat
	seen := map[ptypes.VideoFormat]bool{}
	for i, f := range fs {
		if i >= maxCamFormats || len(out) >= ptypes.MaxVideoFormats {
			break
		}
		if f.w <= 0 || f.h <= 0 || f.w > ptypes.MaxVideoDimension || f.h > ptypes.MaxVideoDimension {
			continue
		}
		for j, fps := range f.maxFPS {
			if j >= 64 || !validCamFPS(fps) {
				continue
			}
			v := ptypes.VideoFormat{Width: f.w, Height: f.h, FPS: math.Round(fps*1000) / 1000, Pix: pix}
			if !seen[v] && len(out) < ptypes.MaxVideoFormats {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

// pickCameraFormat chooses the device format and frame-rate range to open
// for want: the best entry of cameraFormats by BestVideoFormat, then the
// device format of that size with the cheapest native subtype whose range
// reaches that rate. ok is false when no format is usable.
func pickCameraFormat(fs []camFormat, want ptypes.VideoFormat, pix ptypes.PixelFormat) (fi, ri int, vf ptypes.VideoFormat, ok bool) {
	list := cameraFormats(fs, pix)
	if want.Pix != ptypes.PixUnknown && want.Pix != pix {
		want.Pix = ptypes.PixUnknown // the output converts; the layout is not negotiable
	}
	best, ok := ptypes.BestVideoFormat(list, want)
	if !ok {
		return 0, 0, ptypes.VideoFormat{}, false
	}
	fi, ri = -1, -1
	bestRank := math.MaxInt
	for i, f := range fs {
		if i >= maxCamFormats {
			break
		}
		if f.w != best.Width || f.h != best.Height {
			continue
		}
		for j, fps := range f.maxFPS {
			if j >= 64 || !validCamFPS(fps) || math.Round(fps*1000)/1000 != best.FPS {
				continue
			}
			if r := nativeRank(f.sub); r < bestRank {
				fi, ri, bestRank = i, j, r
			}
		}
	}
	if fi < 0 {
		return 0, 0, ptypes.VideoFormat{}, false
	}
	return fi, ri, best, true
}

// ---------------------------------------------------------------- frames

// maxPlaneStride bounds the bytes per row CoreVideo may report.
const maxPlaneStride = 4*ptypes.MaxVideoDimension + 4096

// planeSpan checks one CVPixelBuffer plane against the frame format and
// returns how many bytes from its base address a RawFrame may expose:
// stride*(rows-1) + the bytes of one row, never more than the plane
// (bpr * planeH). w and h are the buffer's size; bpr and planeH come from
// CVPixelBufferGetBytesPerRowOfPlane / GetHeightOfPlane.
func planeSpan(pix ptypes.PixelFormat, plane, w, h, bpr, planeH int) (int, bool) {
	if w <= 0 || h <= 0 || w > ptypes.MaxVideoDimension || h > ptypes.MaxVideoDimension {
		return 0, false
	}
	ms, rows := pix.MinStride(plane, w), pix.PlaneRows(plane, h)
	if ms <= 0 || rows <= 0 || bpr < ms || bpr > maxPlaneStride || planeH < rows || planeH > ptypes.MaxVideoDimension {
		return 0, false
	}
	return bpr*(rows-1) + ms, true
}

// ---------------------------------------------------------------- screens

// fitSize scales src to fit inside max keeping the aspect ratio (at
// least 1x1); zero when an input is not positive.
func fitSize(src, limit image.Point) image.Point {
	if src.X <= 0 || src.Y <= 0 || limit.X <= 0 || limit.Y <= 0 {
		return image.Point{}
	}
	w, h := limit.X, int(int64(src.Y)*int64(limit.X)/int64(src.X))
	if h > limit.Y {
		h, w = limit.Y, int(int64(src.X)*int64(limit.Y)/int64(src.Y))
	}
	return image.Pt(max(w, 1), max(h, 1))
}

// streamSize converts a source size in points and its scale to the even
// pixel size requested from SCStreamConfiguration, bounded by
// MaxVideoDimension (keeping the aspect ratio).
func streamSize(wPt, hPt, scale float64) (int, int, bool) {
	if !(scale > 0) || scale > 8 {
		scale = 1
	}
	w, h := wPt*scale, hPt*scale
	if !(w >= 2) || !(h >= 2) || math.IsInf(w, 0) || math.IsInf(h, 0) {
		return 0, 0, false
	}
	if m := math.Max(w, h); m > ptypes.MaxVideoDimension {
		w, h = w*ptypes.MaxVideoDimension/m, h*ptypes.MaxVideoDimension/m
	}
	wi, hi := int(w)&^1, int(h)&^1
	if wi < 2 || hi < 2 {
		return 0, 0, false
	}
	return wi, hi, true
}

// cgRect converts a CGRect (points) to an image.Rectangle, bounded so
// that hostile or infinite values cannot overflow.
func cgRect(x, y, w, h float64) image.Rectangle {
	clamp := func(v float64) int {
		if math.IsNaN(v) {
			return 0
		}
		return int(math.Max(-1e6, math.Min(1e6, v)))
	}
	if !(w > 0) || !(h > 0) {
		return image.Rectangle{}
	}
	x0, y0 := clamp(x), clamp(y)
	return image.Rect(x0, y0, x0+clamp(w), y0+clamp(h))
}

// windowTitle builds the picker title of a window: "App: title", "App"
// or "title", bounded.
func windowTitle(app, title string) string {
	app, title = strings.TrimSpace(app), strings.TrimSpace(title)
	switch {
	case app != "" && title != "" && title != app:
		return ptypes.TruncateLabel(app + ": " + title)
	case app != "":
		return ptypes.TruncateLabel(app)
	}
	return ptypes.TruncateLabel(title)
}

// ---------------------------------------------------------------- selectors

// objcMethodSpec is a method implemented in Go on a runtime-built class,
// with its Objective-C type encoding.
type objcMethodSpec struct{ sel, types string }

// Delegate and observer methods of the capture classes.
var (
	selCaptureSample = objcMethodSpec{"captureOutput:didOutputSampleBuffer:fromConnection:", "v@:@^{opaqueCMSampleBuffer=}@"}
	selSCKSample     = objcMethodSpec{"stream:didOutputSampleBuffer:ofType:", "v@:@^{opaqueCMSampleBuffer=}q"}
	selSCKStopped    = objcMethodSpec{"stream:didStopWithError:", "v@:@@"}
	selNotification  = objcMethodSpec{"browserGoCaptureNotification:", "v@:@"}
)

// Block signatures of the completion handlers the backend passes.
const (
	sigBlockBool      = "v@?c"            // void (^)(BOOL)
	sigBlockError     = "v@?@"            // void (^)(NSError *)
	sigBlockObjError  = "v@?@@"           // void (^)(id, NSError *)
	sigBlockImageErr  = "v@?^{CGImage=}@" // void (^)(CGImageRef, NSError *)
	sigBlockEnumerate = "v@?@Q^c"         // void (^)(id, NSUInteger, BOOL *)
)

// selectorArgs counts the arguments of a selector (its colons).
func selectorArgs(sel string) int { return strings.Count(sel, ":") }

// encodingArgs counts the argument types of an Objective-C method or
// block type encoding (after the return type; offsets and qualifiers are
// skipped). It returns -1 for a malformed encoding.
func encodingArgs(enc string) int {
	n := -1 // the return type is not an argument
	for i := 0; i < len(enc); {
		for i < len(enc) && strings.IndexByte("rnNoORV", enc[i]) >= 0 {
			i++ // type qualifiers
		}
		if i >= len(enc) {
			return -1
		}
		j, ok := skipEncType(enc, i, 0)
		if !ok {
			return -1
		}
		i = j
		for i < len(enc) && enc[i] >= '0' && enc[i] <= '9' {
			i++ // frame offsets
		}
		n++
	}
	return n
}

// skipEncType returns the index after the type encoded at enc[i].
func skipEncType(enc string, i, depth int) (int, bool) {
	if i >= len(enc) || depth > 32 {
		return 0, false
	}
	switch c := enc[i]; c {
	case '^':
		return skipEncType(enc, i+1, depth+1)
	case '@':
		if i+1 < len(enc) && enc[i+1] == '?' {
			return i + 2, true // block
		}
		if i+1 < len(enc) && enc[i+1] == '"' {
			end := strings.IndexByte(enc[i+2:], '"')
			if end < 0 {
				return 0, false
			}
			return i + 3 + end, true
		}
		return i + 1, true
	case '{', '(', '[':
		closer := map[byte]byte{'{': '}', '(': ')', '[': ']'}[c]
		level := 0
		for j := i; j < len(enc); j++ {
			switch enc[j] {
			case '{', '(', '[':
				level++
			case '}', ')', ']':
				level--
				if level == 0 {
					if enc[j] != closer {
						return 0, false
					}
					return j + 1, true
				}
			}
		}
		return 0, false
	}
	if strings.IndexByte("cislqCISLQfdBv*#:?", enc[i]) >= 0 {
		return i + 1, true
	}
	return 0, false
}

// ---------------------------------------------------------------- audio ring

// captureRing buffers captured audio between the AudioQueue callback
// thread and Read. write never waits for the reader (only for the short
// critical section): beyond the capacity it drops the oldest samples.
type captureRing struct {
	ch     int
	readMu sync.Mutex // serialises readers

	mu      sync.Mutex
	buf     []float32
	r, n    int   // read index and count, in samples
	total   int64 // frames written since the start
	dropped int64 // frames dropped for a slow reader
	at      time.Time
	err     error
	notify  chan struct{} // capacity 1: data arrived
	done    chan struct{} // closed by close

	waitHook func() // tests: called before a reader waits for more data
}

func newCaptureRing(channels, frames int) *captureRing {
	if channels < 1 {
		channels = 1
	}
	if frames < 1 {
		frames = 1
	}
	return &captureRing{ch: channels, buf: make([]float32, channels*frames),
		notify: make(chan struct{}, 1), done: make(chan struct{})}
}

// write appends interleaved samples captured up to at (a trailing
// partial frame is ignored).
func (q *captureRing) write(p []float32, at time.Time) {
	p = p[:len(p)/q.ch*q.ch]
	if len(p) == 0 {
		return
	}
	q.mu.Lock()
	if q.err != nil {
		q.mu.Unlock()
		return
	}
	q.total += int64(len(p) / q.ch)
	q.at = at
	if len(p) > len(q.buf) {
		q.dropped += int64((len(p) - len(q.buf)) / q.ch)
		p = p[len(p)-len(q.buf):]
	}
	if over := q.n + len(p) - len(q.buf); over > 0 {
		q.r = (q.r + over) % len(q.buf)
		q.n -= over
		q.dropped += int64(over / q.ch)
	}
	w := (q.r + q.n) % len(q.buf)
	c := copy(q.buf[w:], p)
	copy(q.buf, p[c:])
	q.n += len(p)
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// read fills p completely, waiting for the producer; it returns the
// ring's error once closed.
func (q *captureRing) read(p []float32) (int, error) {
	if len(p) == 0 || len(p)%q.ch != 0 {
		return 0, ptypes.ErrCaptureFormat
	}
	q.readMu.Lock()
	defer q.readMu.Unlock()
	filled := 0
	for {
		q.mu.Lock()
		if q.err != nil {
			err := q.err
			q.mu.Unlock()
			return 0, err
		}
		if k := min(q.n, len(p)-filled); k > 0 {
			c := copy(p[filled:filled+k], q.buf[q.r:min(q.r+k, len(q.buf))])
			copy(p[filled+c:filled+k], q.buf[:k-c])
			q.r = (q.r + k) % len(q.buf)
			q.n -= k
			filled += k
		}
		q.mu.Unlock()
		if filled == len(p) {
			return len(p), nil
		}
		if q.waitHook != nil {
			q.waitHook()
		}
		select {
		case <-q.notify:
		case <-q.done:
		}
	}
}

// close ends the ring with err (first caller wins) and wakes readers.
func (q *captureRing) close(err error) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return false
	}
	q.err = err
	close(q.done)
	return true
}

func (q *captureRing) errValue() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.err
}

// buffered returns the frames waiting for Read.
func (q *captureRing) buffered() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n / q.ch
}

// position returns the frames captured so far and when the last arrived.
func (q *captureRing) position() (int64, time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.total, q.at
}

// micBuffers returns the AudioQueue buffer size (frames) and count for a
// capture config: buffers of cfg.Frames (at least 5 ms, at most 100 ms),
// enough of them to cover about 60 ms, 3 to 16.
func micBuffers(rate, frames int) (size, count int) {
	lo, hi := max(rate/200, 1), max(rate/10, 1)
	size = min(max(frames, lo), hi)
	count = min(max((rate*60/1000+size-1)/size, 3), 16)
	return size, count
}
