package mstream

import "math"

// Device describes one capture device as constraint selection sees it.
// It is plain data so that mstream does not import platform (design b.1):
// media/mstream/capturesrc converts platform.DeviceInfo into Devices.
type Device struct {
	ID      string // backend id (the engine hashes it per origin for pages)
	GroupID string
	Kind    Kind
	Label   string
	Facing  string // "user", "environment" or "" (unknown)
	// Formats are the native modes of a camera (or screen). A camera
	// without enumerable formats gets DefaultFormat.
	Formats []Format
	// SampleRate and Channels are the native format of a microphone (0:
	// 48000 Hz mono).
	SampleRate, Channels int
	// Latency of the capture path in seconds (0: DefaultAudioLatency).
	Latency float64
	// NoProcessing: the device path cannot run audio processing (echo
	// cancellation, noise suppression, gain control), e.g. a loopback
	// source. Microphones normally can.
	NoProcessing bool
	// Display marks a screen/window/tab source (getDisplayMedia rules).
	Display bool
}

// Format is a native video mode.
type Format struct {
	Width, Height int
	FPS           float64
}

// DefaultFormat is assumed for a camera that lists no formats, and is the
// size and rate getUserMedia prefers when nothing is asked for
// (Chromium's default 640x480 at 30 fps).
var DefaultFormat = Format{Width: 640, Height: 480, FPS: 30}

// Audio defaults (Chromium's capture settings).
const (
	DefaultAudioLatency    = 0.01  // seconds, reported as latency
	ProcessedSampleRate    = 48000 // the audio processing module runs at 48 kHz
	DefaultSampleSize      = 16
	MaxProcessedChannels   = 2
	defaultNativeRate      = 48000
	defaultNativeChannels  = 1
	maxConstraintDimension = 1 << 20 // larger width/height values are treated as this
)

// ResizeMode values.
const (
	ResizeNone         = "none"
	ResizeCropAndScale = "crop-and-scale"
)

// AdapterSettings tell a track's video adapter how to turn source frames
// into track frames (Chromium's VideoTrackAdapterSettings).
type AdapterSettings struct {
	// TargetWidth/Height: rescale to at most this size (0: keep the source
	// size, resizeMode "none").
	TargetWidth, TargetHeight int
	// MinAspect/MaxAspect bound the output aspect ratio (0 = none).
	MinAspect, MaxAspect float64
	// MaxFPS decimates the source rate (0: none).
	MaxFPS float64
}

// Selection is the result of SelectSettings.
type Selection struct {
	Device   Device
	Format   Format // native format to open (video)
	Settings Settings
	Adapter  AdapterSettings
	// Audio: whether the audio processing module runs (echo cancellation,
	// noise suppression or gain control is on).
	Processing bool
}

// DesiredSize computes the size a track adapter produces from a source
// frame of w x h (Chromium's VideoTrackAdapter::CalculateDesiredSize):
// clamp to the target size, then narrow or shorten to the aspect range.
func (a AdapterSettings) DesiredSize(w, h int) (int, int) {
	if a.TargetWidth <= 0 || a.TargetHeight <= 0 {
		return w, h
	}
	w = clampDim(min(w, a.TargetWidth))
	h = clampDim(min(h, a.TargetHeight))
	if w > 0 && h > 0 {
		r := float64(w) / float64(h)
		if a.MaxAspect > 0 && r > a.MaxAspect {
			w = clampDim(int(float64(h) * a.MaxAspect))
		} else if a.MinAspect > 0 && r < a.MinAspect {
			h = clampDim(int(float64(w) / a.MinAspect))
		}
	}
	return w, h
}

func clampDim(v int) int {
	if v < 1 {
		return 1
	}
	if v > maxConstraintDimension {
		return maxConstraintDimension
	}
	return v
}

// floorDim converts a resolution-set coordinate to pixels: truncation
// with a small tolerance (375.0000001 is 375), as Chromium's results show.
func floorDim(v float64) int {
	if math.IsNaN(v) || v < 1 {
		return 1
	}
	if v > maxConstraintDimension {
		return maxConstraintDimension
	}
	return int(math.Floor(v + 1e-6))
}
