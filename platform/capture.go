package platform

import (
	"sync"

	"browser/platform/headless"
	"browser/platform/internal/ptypes"
)

// Media capture (cameras, microphones, screens). The types live in
// platform/internal/ptypes (capture.go) and are re-exported here. Every
// function dispatches to the current CaptureBackend: the native backend
// of the OS (capture_unix.go, capture_windows.go, capture_darwin.go), or
// synthetic devices installed with UseFakeCapture / SetCaptureBackend
// (the --use-fake-device-for-media-stream switch and tests).
type (
	DeviceKind           = ptypes.DeviceKind
	DeviceInfo           = ptypes.DeviceInfo
	PixelFormat          = ptypes.PixelFormat
	VideoFormat          = ptypes.VideoFormat
	RawFrame             = ptypes.RawFrame
	VideoCapture         = ptypes.VideoCapture
	AudioCaptureConfig   = ptypes.AudioCaptureConfig
	AudioProcessingFlags = ptypes.AudioProcessingFlags
	AudioCapture         = ptypes.AudioCapture
	DisplayKind          = ptypes.DisplayKind
	DisplaySource        = ptypes.DisplaySource
	ScreenCapturer       = ptypes.ScreenCapturer
	CaptureBackend       = ptypes.CaptureBackend
	CaptureClock         = ptypes.CaptureClock
	VoiceOutputter       = ptypes.VoiceOutputter
)

const (
	AudioInput  = ptypes.AudioInput
	AudioOutput = ptypes.AudioOutput
	VideoInput  = ptypes.VideoInput

	PixUnknown = ptypes.PixUnknown
	PixI420    = ptypes.PixI420
	PixNV12    = ptypes.PixNV12
	PixNV21    = ptypes.PixNV21
	PixYUY2    = ptypes.PixYUY2
	PixUYVY    = ptypes.PixUYVY
	PixMJPEG   = ptypes.PixMJPEG
	PixBGRA    = ptypes.PixBGRA
	PixRGBA    = ptypes.PixRGBA
	PixRGB24   = ptypes.PixRGB24

	DisplayMonitor = ptypes.DisplayMonitor
	DisplayWindow  = ptypes.DisplayWindow
)

// Capture errors (see ptypes for the DOM exception each maps to).
var (
	ErrNoCapture      = ptypes.ErrNoCapture
	ErrDeviceNotFound = ptypes.ErrDeviceNotFound
	ErrCaptureDenied  = ptypes.ErrCaptureDenied
	ErrDeviceBusy     = ptypes.ErrDeviceBusy
	ErrDeviceLost     = ptypes.ErrDeviceLost
	ErrCaptureClosed  = ptypes.ErrCaptureClosed
	ErrCaptureFormat  = ptypes.ErrCaptureFormat
	ErrCaptureStarted = ptypes.ErrCaptureStarted
)

// DefaultVideoFormat is what OpenCamera opens for a zero VideoFormat.
var DefaultVideoFormat = ptypes.DefaultVideoFormat

// BestVideoFormat picks the entry of formats closest to want.
func BestVideoFormat(formats []VideoFormat, want VideoFormat) (VideoFormat, bool) {
	return ptypes.BestVideoFormat(formats, want)
}

var (
	captureMu      sync.Mutex
	captureBackend CaptureBackend // nil: native
	captureGen     uint64         // bumped by every SetCaptureBackend
)

// CaptureBackendGeneration identifies the current capture backend: it
// changes with every SetCaptureBackend (and its restore), so that state
// kept for open devices (capturesrc's shared cameras) is not reused
// across backends.
func CaptureBackendGeneration() uint64 {
	captureMu.Lock()
	defer captureMu.Unlock()
	return captureGen
}

func currentCapture() CaptureBackend {
	captureMu.Lock()
	b := captureBackend
	captureMu.Unlock()
	if b == nil {
		return nativeCapture()
	}
	return b
}

// SetCaptureBackend replaces the capture backend for the whole process
// (nil restores the native one) and returns a function that restores the
// previous backend. Watchers registered on the old backend stay there.
func SetCaptureBackend(b CaptureBackend) (restore func()) {
	captureMu.Lock()
	prev := captureBackend
	captureBackend = b
	captureGen++
	captureMu.Unlock()
	return func() {
		captureMu.Lock()
		captureBackend = prev
		captureGen++
		captureMu.Unlock()
	}
}

// UseFakeCapture installs synthetic devices (fake-camera-0, fake-mic-0,
// fake-screen-0; see headless.CaptureOptions), as Chromium's
// --use-fake-device-for-media-stream does, and returns the set so that
// tests can unplug devices or inspect it.
func UseFakeCapture(o headless.CaptureOptions) (*headless.CaptureSet, error) {
	s, err := headless.NewCaptureSet(o)
	if err != nil {
		return nil, err
	}
	SetCaptureBackend(s)
	return s, nil
}

// Devices lists capture devices (and audio outputs, for
// enumerateDevices), the default of each kind first.
func Devices() ([]DeviceInfo, error) { return currentCapture().Devices() }

// WatchDevices calls fn (on a backend goroutine) after the device list
// changed. cancel stops the notifications.
func WatchDevices(fn func()) (cancel func()) { return currentCapture().WatchDevices(fn) }

// OpenCamera opens a camera ("" = default) in the format closest to want
// (zero = DefaultVideoFormat). The capture's Format says what was opened.
func OpenCamera(deviceID string, want VideoFormat) (VideoCapture, error) {
	if want.Width < 0 || want.Height < 0 || want.Width > ptypes.MaxVideoDimension ||
		want.Height > ptypes.MaxVideoDimension || want.FPS < 0 || want.FPS > ptypes.MaxVideoFPS {
		return nil, ErrCaptureFormat
	}
	return currentCapture().OpenCamera(deviceID, want)
}

// OpenAudioInput opens a microphone (or a loopback/monitor source).
func OpenAudioInput(c AudioCaptureConfig) (AudioCapture, error) {
	c, err := ptypes.NormalizeAudioCaptureConfig(c)
	if err != nil {
		return nil, err
	}
	return currentCapture().OpenAudioInput(c)
}

// ScreenCapture returns the screen capturer for the window system of w
// (nil w: the default display). ErrNoCapture when the backend has none.
func ScreenCapture(w Window) (ScreenCapturer, error) { return currentCapture().ScreenCapture(w) }

// RequestOSCapturePermission asks the OS for capture permission (macOS
// TCC; Windows privacy settings are checked, not prompted). It returns
// ErrCaptureDenied when the OS refuses, nil where there is no OS
// permission. Call it only after the browser's own prompt was accepted.
func RequestOSCapturePermission(kind DeviceKind) error {
	return currentCapture().RequestOSCapturePermission(kind)
}

// noCapture is the backend of a platform without any capture support (and
// the base the per-OS backends embed for what they lack).
type noCapture struct{}

func (noCapture) Devices() ([]DeviceInfo, error)         { return nil, nil }
func (noCapture) WatchDevices(fn func()) (cancel func()) { return func() {} }
func (noCapture) OpenCamera(string, VideoFormat) (VideoCapture, error) {
	return nil, ErrDeviceNotFound
}
func (noCapture) OpenAudioInput(AudioCaptureConfig) (AudioCapture, error) {
	return nil, ErrDeviceNotFound
}
func (noCapture) ScreenCapture(Window) (ScreenCapturer, error) { return nil, ErrNoCapture }
func (noCapture) RequestOSCapturePermission(DeviceKind) error  { return nil }
