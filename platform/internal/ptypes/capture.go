package ptypes

import (
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"time"
)

// Media capture: cameras, microphones and screens. Package platform
// re-exports everything here; the design is in the videoconferencing
// design document, section b.6 "Capture (platform)".
//
// Device ids are backend ids ("v4l2:/dev/v4l/by-id/...", "pulse:...",
// "fake:camera-0"). They are stable across runs where the OS allows it and
// are never shown to pages (the engine hashes them per origin). An empty
// id means the system default device of the kind.

// DeviceKind is the kind of a capture or output device.
type DeviceKind int

const (
	AudioInput DeviceKind = iota + 1
	AudioOutput
	VideoInput
)

func (k DeviceKind) String() string {
	switch k {
	case AudioInput:
		return "audioinput"
	case AudioOutput:
		return "audiooutput"
	case VideoInput:
		return "videoinput"
	}
	return fmt.Sprintf("DeviceKind(%d)", int(k))
}

// DeviceInfo describes one device. Labels come from the OS and are
// untrusted text (bounded by backends to MaxDeviceLabel bytes).
type DeviceInfo struct {
	ID      string // backend id, never shown to pages
	Kind    DeviceKind
	Label   string
	GroupID string // devices of one physical product share it ("" = none)
	Default bool   // the system default of its kind
	// Formats lists what a camera can deliver (VideoInput only; may be
	// empty when the backend cannot enumerate without opening).
	Formats []VideoFormat
	// SampleRate and Channels are the native format of an audio device,
	// 0 when unknown.
	SampleRate, Channels int
	// Facing is "user", "environment" or "" (unknown), for cameras.
	Facing string
}

// PixelFormat is the memory layout of a raw video frame.
type PixelFormat int

const (
	PixUnknown PixelFormat = iota
	PixI420                // planar Y, U, V; chroma halved both ways
	PixNV12                // Y plane + interleaved UV plane (U first)
	PixNV21                // Y plane + interleaved VU plane (V first)
	PixYUY2                // packed Y0 U Y1 V (V4L2 YUYV)
	PixUYVY                // packed U Y0 V Y1
	PixMJPEG               // one JPEG image per frame in Planes[0] (Strides[0] = 0)
	PixBGRA                // 32 bpp B, G, R, A/X bytes (little-endian ARGB/XRGB)
	PixRGBA                // 32 bpp R, G, B, A/X bytes
	PixRGB24               // 24 bpp R, G, B bytes
)

var pixNames = [...]string{"unknown", "I420", "NV12", "NV21", "YUY2", "UYVY", "MJPEG", "BGRA", "RGBA", "RGB24"}

func (p PixelFormat) String() string {
	if p >= 0 && int(p) < len(pixNames) {
		return pixNames[p]
	}
	return fmt.Sprintf("PixelFormat(%d)", int(p))
}

// Planes returns how many planes a frame of this format uses.
func (p PixelFormat) Planes() int {
	switch p {
	case PixI420:
		return 3
	case PixNV12, PixNV21:
		return 2
	case PixYUY2, PixUYVY, PixMJPEG, PixBGRA, PixRGBA, PixRGB24:
		return 1
	}
	return 0
}

// MinStride returns the smallest valid stride in bytes of plane i for a
// frame width w (0 for a plane the format does not have, and for MJPEG).
func (p PixelFormat) MinStride(i, w int) int {
	switch p {
	case PixI420:
		if i == 0 {
			return w
		}
		if i <= 2 {
			return (w + 1) / 2
		}
	case PixNV12, PixNV21:
		if i == 0 {
			return w
		}
		if i == 1 {
			return (w + 1) / 2 * 2
		}
	case PixYUY2, PixUYVY:
		if i == 0 {
			return (w + 1) / 2 * 4
		}
	case PixBGRA, PixRGBA:
		if i == 0 {
			return w * 4
		}
	case PixRGB24:
		if i == 0 {
			return w * 3
		}
	}
	return 0
}

// PlaneRows returns the number of rows of plane i for a frame height h.
func (p PixelFormat) PlaneRows(i, h int) int {
	if p.MinStride(i, 2) == 0 {
		return 0
	}
	if i > 0 && (p == PixI420 || p == PixNV12 || p == PixNV21) {
		return (h + 1) / 2
	}
	return h
}

// VideoFormat is a camera or screen mode. FPS 0 means "unknown/any".
type VideoFormat struct {
	Width, Height int
	FPS           float64
	Pix           PixelFormat
}

func (f VideoFormat) String() string {
	return fmt.Sprintf("%dx%d@%g %v", f.Width, f.Height, f.FPS, f.Pix)
}

// RawFrame is one captured frame. It is valid only during the deliver
// callback: the backend reuses (or unmaps) the memory afterwards, so a
// consumer that keeps it must copy (convert) it inside the callback.
type RawFrame struct {
	Format   VideoFormat
	Planes   [3][]byte
	Strides  [3]int
	Captured time.Time // when the device captured it (best estimate)
	Rotation int       // clockwise degrees the image must be rotated for display: 0, 90, 180, 270
}

// Validate checks that the planes are large enough for the format, so
// that converters can index them without further checks. MJPEG frames
// only need a non-empty Planes[0].
func (f *RawFrame) Validate() error {
	w, h := f.Format.Width, f.Format.Height
	if w <= 0 || h <= 0 || w > MaxVideoDimension || h > MaxVideoDimension {
		return ErrCaptureFormat
	}
	p := f.Format.Pix
	if p == PixMJPEG {
		if len(f.Planes[0]) == 0 {
			return ErrCaptureFormat
		}
		return nil
	}
	n := p.Planes()
	if n == 0 {
		return ErrCaptureFormat
	}
	for i := 0; i < n; i++ {
		ms, rows := p.MinStride(i, w), p.PlaneRows(i, h)
		st := f.Strides[i]
		if st < ms {
			return ErrCaptureFormat
		}
		if need := st*(rows-1) + ms; len(f.Planes[i]) < need {
			return ErrCaptureFormat
		}
	}
	return nil
}

// VideoCapture is an open camera or screen capture session.
//
// Threading: Start runs deliver on a backend goroutine, one frame at a
// time; deliver must return within a frame interval (convert or copy,
// never block on the page). Close may be called from any goroutine,
// including from inside deliver; it returns promptly and does not wait
// for a running deliver. So at most one deliver call (running, or
// committed just before Close) may still happen after Close returns;
// consumers that need a hard stop wait for Done (never from inside
// deliver) or ignore frames after they closed. Backends release frame
// memory only after the running deliver returned. Done is closed once the
// backend goroutine has exited (after Close, or when the device is lost:
// Err then says why).
type VideoCapture interface {
	Start(deliver func(*RawFrame)) error
	// Format is the format negotiated at open. Window captures follow
	// resizes, so the size of a frame may differ: RawFrame.Format is
	// authoritative for each frame.
	Format() VideoFormat
	Done() <-chan struct{}
	Err() error
	Close() error
}

// AudioCaptureConfig requests a capture stream. Zero fields pick
// defaults: 48000 Hz, mono, 10 ms frames.
type AudioCaptureConfig struct {
	DeviceID   string
	SampleRate int
	Channels   int
	Frames     int  // frames per buffer, normally 10 ms
	Voice      bool // ask the OS for communications processing (AEC/NS/AGC) if it has one
	Loopback   bool // capture what the system plays (monitor/loopback), not a microphone
}

// AudioProcessingFlags says what the OS capture path already does, so
// that rtc/audioproc does not do it twice.
type AudioProcessingFlags struct{ EchoCancelled, NoiseSuppressed, GainControlled bool }

// AudioCapture is an open microphone (or loopback) stream delivering
// interleaved float32 samples in [-1, 1] at the configured rate and
// channel count (backends convert).
type AudioCapture interface {
	// Read fills p completely (len(p) must be a positive multiple of
	// Channels, else ErrCaptureFormat), blocking until enough samples
	// were captured, and returns len(p). After Close or device loss it
	// returns the error (ErrCaptureClosed, ErrDeviceLost, ...). When the
	// reader falls behind, backends drop the oldest audio (bounded
	// buffer, at most MaxAudioCaptureBuffer).
	Read(p []float32) (n int, err error)
	// Position returns the number of frames the device captured since
	// the stream started (read or still buffered) and when that count
	// was valid.
	Position() (frames int64, at time.Time)
	// Latency is the delay between capture of the next frame Read would
	// return and now (buffered audio plus device latency).
	Latency() time.Duration
	Processing() AudioProcessingFlags
	Config() AudioCaptureConfig
	Done() <-chan struct{}
	Err() error
	Close() error
}

// DisplayKind is the kind of a capturable display source.
type DisplayKind int

const (
	DisplayMonitor DisplayKind = iota + 1
	DisplayWindow
)

func (k DisplayKind) String() string {
	switch k {
	case DisplayMonitor:
		return "monitor"
	case DisplayWindow:
		return "window"
	}
	return fmt.Sprintf("DisplayKind(%d)", int(k))
}

// DisplaySource is a screen or window that can be captured. Titles are
// untrusted text, shown only in the browser-drawn picker.
type DisplaySource struct {
	ID     string
	Kind   DisplayKind
	Title  string
	Bounds image.Rectangle
}

// ScreenCapturer captures monitors and windows.
type ScreenCapturer interface {
	// SystemPicker reports that the OS picks the source (portal,
	// SCContentSharingPicker): Sources is then empty and Open("") shows
	// the OS dialog.
	SystemPicker() bool
	Sources() ([]DisplaySource, error)
	Thumbnail(id string, max image.Point) (*image.RGBA, error)
	Open(id string, fps float64, cursor bool) (VideoCapture, error)
}

// CaptureBackend is what package platform's capture functions dispatch
// to: the native backend of the OS, or synthetic devices
// (headless.CaptureSet) installed with platform.SetCaptureBackend.
type CaptureBackend interface {
	Devices() ([]DeviceInfo, error)
	WatchDevices(fn func()) (cancel func())
	OpenCamera(deviceID string, want VideoFormat) (VideoCapture, error)
	OpenAudioInput(c AudioCaptureConfig) (AudioCapture, error)
	ScreenCapture(w Window) (ScreenCapturer, error)
	RequestOSCapturePermission(kind DeviceKind) error
}

// Capture errors. The engine maps them to DOM exceptions:
// ErrCaptureDenied -> NotAllowedError, ErrDeviceNotFound -> NotFoundError,
// ErrDeviceBusy and ErrDeviceLost -> NotReadableError (or track "ended"),
// ErrCaptureFormat -> OverconstrainedError/NotReadableError,
// ErrNoCapture -> NotSupportedError/NotFoundError.
var (
	ErrNoCapture      = errors.New("platform: capture not available")
	ErrDeviceNotFound = errors.New("platform: capture device not found")
	ErrCaptureDenied  = errors.New("platform: capture permission denied by the system")
	ErrDeviceBusy     = errors.New("platform: capture device busy")
	ErrDeviceLost     = errors.New("platform: capture device lost")
	ErrCaptureClosed  = errors.New("platform: capture closed")
	ErrCaptureFormat  = errors.New("platform: unsupported capture format")
	ErrCaptureStarted = errors.New("platform: capture already started")
)

// Capture limits shared by all backends.
const (
	MaxVideoDimension     = 8192        // width or height of a captured frame
	MaxVideoFPS           = 240         // requested or reported frame rate
	MaxVideoFormats       = 512         // formats listed per camera
	MaxCaptureDevices     = 64          // devices of one kind reported by a backend
	MaxDeviceLabel        = 256         // bytes of a device label or source title
	MaxDisplaySources     = 256         // screens + windows listed
	MaxAudioCaptureBuffer = time.Second // audio buffered for a slow reader before dropping
	MaxAudioCaptureFrames = 48000       // frames per Read buffer (Frames field)
)

// Audio capture defaults.
const (
	DefaultCaptureRate     = 48000
	DefaultCaptureChannels = 1
	DefaultCaptureFrame    = 10 * time.Millisecond
)

// DefaultVideoFormat is opened when OpenCamera gets a zero VideoFormat
// (Chromium's default getUserMedia size).
var DefaultVideoFormat = VideoFormat{Width: 640, Height: 480, FPS: 30}

// NormalizeAudioCaptureConfig fills defaults and validates ranges.
func NormalizeAudioCaptureConfig(c AudioCaptureConfig) (AudioCaptureConfig, error) {
	if c.SampleRate == 0 {
		c.SampleRate = DefaultCaptureRate
	}
	if c.Channels == 0 {
		c.Channels = DefaultCaptureChannels
	}
	if c.SampleRate < AudioMinRate || c.SampleRate > AudioMaxRate || c.Channels < 1 || c.Channels > AudioMaxChannels {
		return c, ErrCaptureFormat
	}
	if c.Frames == 0 {
		c.Frames = c.SampleRate / 100
	}
	if c.Frames < 1 || c.Frames > MaxAudioCaptureFrames {
		return c, ErrCaptureFormat
	}
	return c, nil
}

// TruncateLabel bounds an OS-provided label or title to MaxDeviceLabel
// bytes without splitting a UTF-8 sequence, and drops control characters.
func TruncateLabel(s string) string {
	out := make([]rune, 0, len(s))
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			continue
		}
		l := len(string(r))
		if n+l > MaxDeviceLabel {
			break
		}
		n += l
		out = append(out, r)
	}
	return string(out)
}

// pixRank orders pixel formats by how cheap they are to convert to I420
// (lower is better).
func pixRank(p PixelFormat) int {
	switch p {
	case PixI420:
		return 0
	case PixNV12, PixNV21:
		return 1
	case PixYUY2, PixUYVY:
		return 2
	case PixBGRA, PixRGBA, PixRGB24:
		return 3
	case PixMJPEG:
		return 4
	}
	return 9
}

// BestVideoFormat picks the format of formats closest to want: zero
// fields of want are "don't care" (DefaultVideoFormat applies to a fully
// zero want). Size distance dominates, then frame rate (a rate at or
// above the wanted one is preferred), then the pixel format (want.Pix if
// set, else the cheapest to convert; MJPEG is used when it is the only
// way to get the size and rate, as cameras offer large sizes at full
// rate only as MJPEG over USB 2). ok is false when formats is empty.
func BestVideoFormat(formats []VideoFormat, want VideoFormat) (best VideoFormat, ok bool) {
	if want == (VideoFormat{}) {
		want = DefaultVideoFormat
	}
	bestScore := math.Inf(1)
	for _, f := range formats {
		if f.Width <= 0 || f.Height <= 0 || f.Pix == PixUnknown {
			continue
		}
		var s float64
		if want.Width > 0 {
			s += math.Abs(float64(f.Width-want.Width)) / float64(want.Width)
		}
		if want.Height > 0 {
			s += math.Abs(float64(f.Height-want.Height)) / float64(want.Height)
		}
		s *= 1000
		if want.FPS > 0 && f.FPS > 0 {
			if f.FPS+0.5 < want.FPS {
				s += 100 * (want.FPS - f.FPS) / want.FPS
			} else {
				s += 1 * (f.FPS - want.FPS) / want.FPS
			}
		}
		if want.Pix != PixUnknown {
			if f.Pix != want.Pix {
				s += 10
			}
		} else {
			s += float64(pixRank(f.Pix))
		}
		if s < bestScore {
			bestScore, best, ok = s, f, true
		}
	}
	return best, ok
}

// CaptureClock drives synthetic capture devices: real time in normal
// use, a manual clock (headless.ManualClock) in tests so that frame and
// sample timing is exact.
type CaptureClock interface {
	Now() time.Time
	// SleepUntil blocks until Now() >= t (true) or cancel is closed
	// (false).
	SleepUntil(t time.Time, cancel <-chan struct{}) bool
}

// RealClock is the wall clock.
type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

func (RealClock) SleepUntil(t time.Time, cancel <-chan struct{}) bool {
	d := time.Until(t)
	if d <= 0 {
		select {
		case <-cancel:
			return false
		default:
			return true
		}
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return true
	case <-cancel:
		return false
	}
}

// Watchers is a small helper for WatchDevices implementations: a set of
// callbacks notified on device changes.
type Watchers struct {
	mu   sync.Mutex
	next int
	fns  map[int]func()
}

// Add registers fn and returns its cancel function. It reports whether
// this was the first watcher (backends start their OS listener then).
func (w *Watchers) Add(fn func()) (cancel func(), first bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fns == nil {
		w.fns = map[int]func(){}
	}
	id := w.next
	w.next++
	first = len(w.fns) == 0
	w.fns[id] = fn
	var once sync.Once
	return func() {
		once.Do(func() {
			w.mu.Lock()
			delete(w.fns, id)
			w.mu.Unlock()
		})
	}, first
}

// Len returns the number of registered watchers.
func (w *Watchers) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.fns)
}

// Notify calls every watcher (outside the lock, on the caller's
// goroutine).
func (w *Watchers) Notify() {
	w.mu.Lock()
	fns := make([]func(), 0, len(w.fns))
	for _, f := range w.fns {
		fns = append(fns, f)
	}
	w.mu.Unlock()
	for _, f := range fns {
		f()
	}
}

// VoiceOutputter is optionally implemented by an AudioCapture opened with
// Voice whose OS voice-processing path cancels echo only of audio it
// renders itself (macOS VoiceProcessingIO: its output bus is the echo
// reference). Call playback must then be opened through the capture, so
// that the far-end audio is part of the reference; the returned stream
// ends (ErrAudioLost) when the capture closes. Several voice outputs may
// be open at once (the backend mixes them; it may refuse past a limit).
// Callers type-assert and fall back to OpenAudio when it is absent or
// fails.
type VoiceOutputter interface {
	OpenVoiceOutput(c AudioConfig) (AudioStream, error)
}
