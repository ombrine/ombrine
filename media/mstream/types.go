package mstream

import (
	"errors"
	"time"

	"browser/media/codec/video"
)

// Kind is the media kind of a track or source.
type Kind int

// Kinds.
const (
	Audio Kind = iota + 1
	Video
)

func (k Kind) String() string {
	switch k {
	case Audio:
		return "audio"
	case Video:
		return "video"
	}
	return ""
}

// AudioChunk is 10 ms of interleaved float32 audio; valid during the
// AudioSink call only.
type AudioChunk struct {
	Data       []float32
	SampleRate int
	Channels   int
	Captured   time.Time
}

// VideoSink receives frames. f is immutable and garbage collected.
type VideoSink interface {
	OnFrame(f *video.Frame, captured time.Time)
}

// AudioSink receives 10 ms chunks.
type AudioSink interface {
	OnAudio(c *AudioChunk)
}

// Wants is what one video sink needs; the source produces the maximum
// over its sinks.
type Wants struct {
	MaxWidth, MaxHeight int
	MaxFPS              float64
}

// Source produces the media of one or more tracks.
type Source interface {
	Kind() Kind
	Label() string
	Remote() bool
	AddVideoSink(s VideoSink, w Wants)
	RemoveVideoSink(s VideoSink)
	AddAudioSink(s AudioSink)
	RemoveAudioSink(s AudioSink)
	Capabilities() Capabilities
	Settings() Settings
	Apply(c Constraints) error
	Stop()
	OnEnded(fn func())
	OnMuted(fn func(muted bool))
}

// Range is a capability range (MediaSettingsRange); Max < Min means none.
type Range struct{ Min, Max float64 }

// Capabilities is MediaTrackCapabilities (only after permission).
type Capabilities struct {
	DeviceID, GroupID string
	Width, Height     Range
	AspectRatio       Range
	FrameRate         Range
	FacingMode        []string
	ResizeMode        []string
	SampleRate        Range
	SampleSize        Range
	ChannelCount      Range
	EchoCancellation  []bool
	AutoGainControl   []bool
	NoiseSuppression  []bool
	Latency           Range
	// EchoCancellationModes lists the string modes ("remote-only") next to
	// the booleans of EchoCancellation.
	EchoCancellationModes []string
	VoiceIsolation        []bool
	DisplaySurface        string
}

// Settings is MediaTrackSettings.
type Settings struct {
	DeviceID, GroupID string
	Width, Height     int
	AspectRatio       float64
	FrameRate         float64
	FacingMode        string
	ResizeMode        string
	SampleRate        int
	SampleSize        int
	ChannelCount      int
	EchoCancellation  bool
	AutoGainControl   bool
	NoiseSuppression  bool
	Latency           float64 // seconds
	DisplaySurface    string  // "monitor", "window", "browser" for display capture
	// EchoCancellationMode is "remote-only" when echo cancellation runs
	// in that mode ("" otherwise: EchoCancellation says on or off).
	EchoCancellationMode string
	VoiceIsolation       bool
	// SuppressLocalAudioPlayback is reported only when it was requested.
	SuppressLocalAudioPlayback *bool
	// LogicalSurface and CursorMode are display capture settings.
	LogicalSurface bool
	CursorMode     string
	// Generated marks media made by the page (Web Audio destination,
	// canvas capture): no device processing settings are reported and
	// the source is not a capture device.
	Generated bool
}

// Constraint is one constrainable property: exact/ideal values or a
// min/max range. Unset fields are nil (WEB-MEDIA decides the final shape;
// additions only).
type Constraint struct {
	Exact, Ideal []string // string-valued (deviceId, facingMode, ...)
	ExactNum     *float64 // numeric exact
	IdealNum     *float64 // numeric ideal
	Min, Max     *float64 // numeric range
	ExactBool    *bool    // boolean exact
	IdealBool    *bool    // boolean ideal
}

// ConstraintSet maps a property name (as in MediaTrackConstraintSet,
// e.g. "width", "deviceId") to its constraint.
type ConstraintSet map[string]Constraint

// Constraints is MediaTrackConstraints: the basic set plus advanced sets
// tried in order.
type Constraints struct {
	Basic    ConstraintSet
	Advanced []ConstraintSet
}

// OverconstrainedError names the constraint that could not be satisfied.
type OverconstrainedError struct {
	Constraint string
	Message    string
}

func (e *OverconstrainedError) Error() string {
	if e.Message != "" {
		return "overconstrained: " + e.Constraint + ": " + e.Message
	}
	return "overconstrained: " + e.Constraint
}

// ErrEnded: the track or source has ended.
var ErrEnded = errors.New("mstream: ended")
