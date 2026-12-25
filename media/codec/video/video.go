// Package video defines the video decoder interface and decoded frames.
// Codec implementations live in subpackages (vp9, av1, vp8, ...) and
// register themselves with Register (and RegisterCaps) from init. YUV to
// RGB conversion for painting lives in yuv.go (ToRGBA, ToRGBAScaled).
//
// Contract summary (see media/README.md for the whole media tree):
//
//   - A Decoder is driven by one goroutine (the pipeline's decode worker)
//     but may use internal worker goroutines (tile / row parallelism),
//     bounded by Options.Threads.
//   - Decode never panics on hostile input: implementations recover at the
//     boundary (Guard) and return an error wrapping ErrCorrupt or
//     ErrUnsupported. After an error the decoder stays usable; inter frames
//     that depend on a lost frame decode from whatever the references hold
//     (memory safe, visually wrong) until the next key frame, as in
//     Chromium's software decoders. The pipeline may call Flush and skip
//     to the next key frame instead.
//   - Frames are immutable once returned. A decoder never writes into a
//     returned frame's planes again; reference buffers are recycled only
//     after the consumer calls Frame.Release (if it never does, the GC
//     reclaims them and the decoder allocates new ones).
//   - Every allocation is bounded by Options limits (frame size) and the
//     sample size; decoders reject frames larger than MaxVideoWidth x
//     MaxVideoHeight / MaxVideoPixels from package media.
package video

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
)

// Frame is a decoded picture in planar YUV (or monochrome when U and V
// are nil). Exactly one of the 8-bit (Y/U/V) or high-bit-depth
// (Y16/U16/V16) plane sets is used, chosen by BitDepth.
type Frame struct {
	Width, Height int // visible size in pixels
	// DisplayWidth/DisplayHeight: intended display size (render_size,
	// sample aspect ratio); 0 = Width/Height.
	DisplayWidth, DisplayHeight int
	BitDepth                    int // 8, 10 or 12
	// ChromaShiftX/Y: log2 subsampling (4:2:0 = 1,1; 4:2:2 = 1,0; 4:4:4 = 0,0).
	ChromaShiftX, ChromaShiftY int

	// Plane sample (x, y) is Y[y*YStride+x], U[y*UVStride+x], ...
	Y, U, V           []byte
	Y16, U16, V16     []uint16
	YStride, UVStride int // in elements (bytes for 8-bit, uint16s otherwise)

	PTS      time.Duration
	Duration time.Duration
	Color    media.ColorInfo

	// SurfaceFrame is non-zero when the frame resides in a hardware
	// decoder's Surface buffer (Android MediaCodec Surface mode) and has
	// no CPU YUV planes. Call Present(render, delay) to display or drop it.
	SurfaceFrame uint64
	presenter    *framePresenter

	// release is shared by copies of the frame (a Frame may be copied by
	// value; the planes are released once, by whichever copy goes first).
	release *frameRelease
}

type frameRelease struct{ fn atomic.Pointer[func()] }
type framePresenter struct {
	fn atomic.Pointer[func(render bool, delay time.Duration)]
}

// IsSurface reports whether the frame is backed by a hardware output
// Surface (no CPU YUV planes).
func (f *Frame) IsSurface() bool { return f != nil && f.SurfaceFrame != 0 }

// SetPresenter installs the callback Present calls (hardware Surface
// decoders only, before the frame is returned).
func (f *Frame) SetPresenter(fn func(render bool, delay time.Duration)) {
	if fn == nil {
		f.presenter = nil
		return
	}
	p := &framePresenter{}
	p.fn.Store(&fn)
	f.presenter = p
}

// Present releases a hardware Surface frame to the display (render=true,
// scheduled delay from now) or drops it (render=false). At most one call
// takes effect; Release drops an unpresented frame.
func (f *Frame) Present(render bool, delay time.Duration) {
	if f == nil || f.presenter == nil {
		return
	}
	if p := f.presenter.fn.Swap(nil); p != nil {
		(*p)(render, delay)
	}
}

// ChromaSize returns the size of the U/V planes.
func (f *Frame) ChromaSize() (w, h int) {
	sx := max(0, min(f.ChromaShiftX, 4))
	sy := max(0, min(f.ChromaShiftY, 4))
	return (f.Width + (1<<uint(sx) - 1)) >> uint(sx), (f.Height + (1<<uint(sy) - 1)) >> uint(sy)
}

// Bytes is the approximate memory held by the frame (for budgets).
func (f *Frame) Bytes() int {
	n := len(f.Y) + len(f.U) + len(f.V)
	n += 2 * (len(f.Y16) + len(f.U16) + len(f.V16))
	return n
}

// HighBitDepth reports whether the 16-bit planes are in use.
func (f *Frame) HighBitDepth() bool { return f.Y16 != nil }

// SetRelease installs the function Release calls (decoders use it to
// return the planes to their buffer pool). Called by decoders only,
// before the frame is returned.
func (f *Frame) SetRelease(fn func()) {
	if fn == nil {
		f.release = nil
		return
	}
	r := &frameRelease{}
	r.fn.Store(&fn)
	f.release = r
}

// Release tells the decoder the consumer no longer reads the planes, so
// the buffers may be reused. Calling it more than once is harmless; the
// frame must not be read afterwards. Not calling it is also correct
// (the buffers are then garbage collected).
func (f *Frame) Release() {
	if f == nil || f.release == nil {
		return
	}
	if p := f.release.fn.Swap(nil); p != nil {
		(*p)()
	}
}

// Decoder decodes one video track. A Decoder is used by a single goroutine
// (the pipeline's decode worker); it must not panic on hostile input
// (recover at the boundary and return an error).
type Decoder interface {
	// Configure sets the codec configuration (media.Track.Config) and the
	// container's coded size (0 when unknown). Called once before Decode
	// and again when an MSE init segment changes the configuration.
	// VP8/VP9 need no configuration (cfg may be nil); AV1 takes the av1C
	// record (its configOBUs may hold the sequence header).
	Configure(cfg []byte, width, height int) error
	// Decode decodes one sample and returns the frames that became ready
	// for display (zero or more, in presentation order). Frame.PTS is the
	// sample's PTS for codecs without reordering. A VP9 superframe or an
	// AV1 temporal unit yields at most one shown frame per sample in
	// practice; hidden (alt-ref) frames produce none.
	Decode(s media.Sample) ([]*Frame, error)
	// Flush drops all decoder state that depends on previous samples
	// (before a seek; the next sample is a key frame). Frames still held
	// for reordering are returned.
	Flush() []*Frame
	// Close releases resources (worker goroutines, pools).
	Close()
}

// Options tunes a decoder. The zero value means defaults.
type Options struct {
	// Threads bounds the worker goroutines one decoder uses (tile and row
	// parallelism). 0 = DefaultThreads().
	Threads int
	// MaxWidth/MaxHeight/MaxPixels lower the media package limits
	// (0 = media.MaxVideoWidth / MaxVideoHeight / MaxVideoPixels).
	MaxWidth, MaxHeight, MaxPixels int
	// NoFilmGrain skips AV1 film grain synthesis (saves time when the
	// pipeline is behind; the picture loses its grain only).
	NoFilmGrain bool
	// SkipLoopFilter skips in-loop deblocking on non-reference frames only
	// when the pipeline is late (allowed because those frames are not
	// used for prediction). Decoders may ignore it.
	SkipLoopFilter bool
	// LowLatency marks a real-time stream (WebRTC): every frame is output
	// as soon as it is decoded. OS and hardware decoders switch to their
	// low-latency modes (Media Foundation MF_LOW_LATENCY, VideoToolbox
	// real-time sessions, V4L2 display delay 0) and H.264 frames are not
	// held for reordering when the SPS rules it out (max_num_reorder_frames
	// 0, Baseline / Constrained Baseline, POC type 2). Decoders that never
	// delay output ignore it.
	LowLatency bool
	// NoPlatform forbids hardware and operating-system codecs for this
	// stream (the per-site hardware video policy, engine/hwvpolicy.go):
	// only the pure-Go decoders run (VP8, VP9, AV1). A codec without one
	// (H.264, HEVC) fails with ErrPlatformNotAllowed. Read when the
	// decoder chooses its backend (the first key frame).
	NoPlatform bool
	// SurfaceLayer, when non-zero, directs a capable hardware decoder
	// (Android MediaCodec) to decode directly to the shell's video layer
	// Surface with this ID instead of copying YUV frames back to Go.
	SurfaceLayer uint32
}

// DefaultThreads is the worker count used when Options.Threads is 0:
// GOMAXPROCS capped at 8.
func DefaultThreads() int {
	n := runtime.GOMAXPROCS(0)
	if n > 8 {
		n = 8
	}
	if n < 1 {
		n = 1
	}
	return n
}

// Limits returns the effective frame size limits of o.
func (o Options) Limits() (maxW, maxH, maxPixels int) {
	maxW, maxH, maxPixels = media.MaxVideoWidth, media.MaxVideoHeight, media.MaxVideoPixels
	if o.MaxWidth > 0 && o.MaxWidth < maxW {
		maxW = o.MaxWidth
	}
	if o.MaxHeight > 0 && o.MaxHeight < maxH {
		maxH = o.MaxHeight
	}
	if o.MaxPixels > 0 && o.MaxPixels < maxPixels {
		maxPixels = o.MaxPixels
	}
	return
}

// Tunable is implemented by decoders that accept Options. NewWithOptions
// calls it right after creating the decoder, before Configure.
type Tunable interface {
	SetOptions(Options)
}

// ImplementationReporter is implemented by decoders and encoders that
// can name the implementation in use (WebRTC statistics:
// decoderImplementation / encoderImplementation, powerEfficientDecoder /
// powerEfficientEncoder). name is "" while none is chosen yet; hardware
// is true for GPU or fixed-function codecs.
type ImplementationReporter interface {
	Implementation() (name string, hardware bool)
}

// ContainerColorSetter is implemented by decoders that can fall back to
// the container's colour description (media.Track.Color) when the
// bitstream leaves matrix/range unspecified. The pipeline calls it after
// creating the decoder, before Configure.
type ContainerColorSetter interface {
	SetContainerColor(media.ColorInfo)
}

// SurfaceLayerSetter is optionally implemented by decoders that can
// decode directly to a hardware Surface layer (Android MediaCodec) and
// switch between Surface mode (layerID > 0) and CPU YUV mode (layerID == 0).
// It reports whether the decoder is now targeting layerID (false when
// unsupported, e.g. a pure-Go decoder). After a mode switch the next
// sample must be a key frame.
type SurfaceLayerSetter interface {
	SetSurfaceLayer(layerID uint32) bool
}

// Errors returned by decoders; they wrap the media package's sentinels so
// errors.Is(err, media.ErrInvalid) works too.
var (
	// ErrCorrupt marks undecodable input; the decoder stays usable.
	ErrCorrupt = fmt.Errorf("video: corrupt data: %w", media.ErrInvalid)
	// ErrUnsupported marks a valid stream using a feature we do not
	// implement (e.g. a VP9 profile or AV1 bit depth we do not decode).
	ErrUnsupported = fmt.Errorf("video: %w", media.ErrUnsupported)
	// ErrTooLarge: the frame exceeds the size limits.
	ErrTooLarge = fmt.Errorf("video: %w", media.ErrTooLarge)
	// ErrNeedKeyFrame: an inter frame arrived before any key frame (after
	// creation or Flush); the sample is dropped.
	ErrNeedKeyFrame = errors.New("video: waiting for a key frame")
	// ErrPlatformNotAllowed: the stream needs a hardware or OS codec
	// and Options.NoPlatform (EncoderConfig.NoPlatform) forbids it. It
	// wraps ErrUnsupported.
	ErrPlatformNotAllowed = fmt.Errorf("%w: hardware/OS codec not allowed for this site", ErrUnsupported)
)

// Corruptf returns an error wrapping ErrCorrupt.
func Corruptf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, args...))
}

// Unsupportedf returns an error wrapping ErrUnsupported.
func Unsupportedf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, args...))
}

// Guard is the defence-in-depth recover at a decoder's API boundary:
//
//	func (d *Decoder) Decode(s media.Sample) (fr []*video.Frame, err error) {
//		defer video.Guard(&err, func() { fr = nil; d.Flush() })
//		...
//	}
//
// A recovered panic becomes an ErrCorrupt error and onPanic restores a
// consistent state. It must be the deferred function itself.
func Guard(err *error, onPanic func()) {
	if r := recover(); r != nil {
		if onPanic != nil {
			onPanic()
		}
		*err = fmt.Errorf("%w: internal error: %v", ErrCorrupt, r)
	}
}

// Factory creates a decoder.
type Factory func() Decoder

// Caps describes what a registered decoder handles, for canPlayType /
// MediaSource.isTypeSupported answers on RFC 6381 codec strings.
type Caps struct {
	Profiles  []int // accepted profile numbers (nil = any)
	BitDepths []int // accepted bit depths (nil = 8 only)
}

var (
	mu    sync.RWMutex
	codec = map[string]Factory{}
	caps  = map[string]Caps{}
)

// Register makes a decoder available for a canonical codec name
// (media.CodecVP9, media.CodecAV1, ...).
func Register(name string, f Factory) {
	mu.Lock()
	codec[name] = f
	mu.Unlock()
}

// RegisterCaps records the profiles and bit depths a decoder supports.
func RegisterCaps(name string, c Caps) {
	mu.Lock()
	caps[name] = c
	mu.Unlock()
}

// New returns a decoder for the codec, or nil when none is registered.
func New(name string) Decoder {
	mu.RLock()
	f := codec[name]
	mu.RUnlock()
	if f == nil {
		return nil
	}
	return f()
}

// FactoryOf returns the factory registered for a codec (nil if none);
// tests that register a stand-in use it to restore the original.
func FactoryOf(name string) Factory {
	mu.RLock()
	defer mu.RUnlock()
	return codec[name]
}

// NewWithOptions is New followed by SetOptions when the decoder is
// Tunable.
func NewWithOptions(name string, o Options) Decoder {
	d := New(name)
	if t, ok := d.(Tunable); ok {
		t.SetOptions(o)
	}
	return d
}

// Supported reports whether a decoder is registered for the codec.
func Supported(name string) bool {
	mu.RLock()
	defer mu.RUnlock()
	return codec[name] != nil
}

// Codecs lists registered codec names.
func Codecs() []string {
	mu.RLock()
	defer mu.RUnlock()
	var s []string
	for k := range codec {
		s = append(s, k)
	}
	sort.Strings(s)
	return s
}

// CodecString is a parsed RFC 6381 / WebM codecs-parameter entry.
type CodecString struct {
	Codec    string // canonical name (media.CodecVP9, ...)
	Profile  int    // -1 when the string does not say
	Level    int    // -1 when the string does not say
	BitDepth int    // 0 when the string does not say (means 8)
}

// ParseCodecString parses one video codecs-parameter entry: "vp8",
// "vp9", "vp8.0", "vp9.0", "vp08.PP.LL.DD...", "vp09.PP.LL.DD...",
// "av01.P.LLT.DD...", "avc1.PPCCLL" / "avc3.*", "hev1.*" / "hvc1.*".
// ok is false for anything else (including malformed parameters).
func ParseCodecString(s string) (cs CodecString, ok bool) {
	s = strings.TrimSpace(s)
	cs = CodecString{Profile: -1, Level: -1}
	parts := strings.Split(s, ".")
	num := func(p string, digits int) (int, bool) {
		if len(p) != digits {
			return 0, false
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return 0, false
		}
		return v, true
	}
	switch strings.ToLower(parts[0]) {
	case "vp8", "vp9":
		// Legacy WebM form; "vp9.0" / "vp9.2" name the profile.
		if strings.EqualFold(parts[0], "vp8") {
			cs.Codec = media.CodecVP8
		} else {
			cs.Codec = media.CodecVP9
		}
		switch len(parts) {
		case 1:
			return cs, true
		case 2:
			v, err := strconv.Atoi(parts[1])
			if err != nil || v < 0 || v > 3 {
				return cs, false
			}
			cs.Profile = v
			return cs, true
		}
		return cs, false
	case "vp08", "vp09":
		if strings.EqualFold(parts[0], "vp08") {
			cs.Codec = media.CodecVP8
		} else {
			cs.Codec = media.CodecVP9
		}
		// vp09.PP.LL.DD[.CC.cp.tc.mc.FF]: the first three are mandatory.
		if len(parts) < 4 || len(parts) > 9 {
			return cs, false
		}
		var ok1, ok2, ok3 bool
		cs.Profile, ok1 = num(parts[1], 2)
		cs.Level, ok2 = num(parts[2], 2)
		cs.BitDepth, ok3 = num(parts[3], 2)
		if !ok1 || !ok2 || !ok3 || cs.Profile > 3 {
			return cs, false
		}
		if cs.BitDepth != 8 && cs.BitDepth != 10 && cs.BitDepth != 12 {
			return cs, false
		}
		for _, p := range parts[4:] {
			if _, ok := num(p, 2); !ok {
				return cs, false
			}
		}
		return cs, true
	case "av01":
		cs.Codec = media.CodecAV1
		// av01.P.LLT.DD[.M.CCC.cp.tc.mc.F]
		if len(parts) < 4 || len(parts) > 10 {
			return cs, false
		}
		var ok1, ok3 bool
		cs.Profile, ok1 = num(parts[1], 1)
		if len(parts[2]) != 3 || (parts[2][2] != 'M' && parts[2][2] != 'H') {
			return cs, false
		}
		lv, ok2 := num(parts[2][:2], 2)
		cs.Level = lv
		cs.BitDepth, ok3 = num(parts[3], 2)
		if !ok1 || !ok2 || !ok3 || cs.Profile > 2 {
			return cs, false
		}
		if cs.BitDepth != 8 && cs.BitDepth != 10 && cs.BitDepth != 12 {
			return cs, false
		}
		return cs, true
	case "avc1", "avc3":
		cs.Codec = media.CodecH264
		if len(parts) == 1 {
			return cs, true
		}
		if len(parts) != 2 || len(parts[1]) != 6 {
			return cs, false
		}
		v, err := strconv.ParseUint(parts[1], 16, 32)
		if err != nil {
			return cs, false
		}
		cs.Profile = int(v >> 16)
		cs.Level = int(v & 0xff)
		return cs, true
	case "hev1", "hvc1":
		cs.Codec = media.CodecHEVC
		return cs, true
	}
	return cs, false
}

// SupportsCodecString reports whether a registered decoder can play the
// codecs-parameter entry s (profile and bit depth checked against the
// decoder's Caps).
func SupportsCodecString(s string) bool {
	cs, ok := ParseCodecString(s)
	if !ok || !Supported(cs.Codec) {
		return false
	}
	mu.RLock()
	c, has := caps[cs.Codec]
	mu.RUnlock()
	if !has {
		return true
	}
	if cs.Profile >= 0 && c.Profiles != nil && !containsInt(c.Profiles, cs.Profile) {
		return false
	}
	bd := cs.BitDepth
	if bd == 0 {
		bd = 8
	}
	if c.BitDepths == nil {
		return bd == 8
	}
	return containsInt(c.BitDepths, bd)
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
