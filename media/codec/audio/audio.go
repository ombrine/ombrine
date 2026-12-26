// Package audio defines the audio decoder interface. Codec
// implementations live in subpackages (opus, aac, vorbis, mp3, flac, pcm)
// and register themselves with Register from init; the resampler and the
// channel mixer live in media/codec/audio/resample and .../mix.
//
// PCM convention: interleaved float32, nominal range [-1, 1] (decoders do
// not clip; the output stage does), channels in WAVE/SMPTE order (FL, FR,
// FC, LFE, BL, BR, FLC, FRC, BC, SL, SR), as Chromium's ChannelLayout
// does. Decoders whose bitstream order differs (Vorbis, Opus mapping
// family 1, AAC channel configurations) remap before returning; Buffer.
// Layout says which speakers the channels are (0 = DefaultLayout).
//
// Decoders parse hostile input: they never panic (Decode recovers at the
// boundary as defence in depth, see Guard), bound every allocation by the
// packet size and the configured format, and never loop without consuming
// input.
package audio

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"browser/media"
)

// Buffer is decoded PCM: interleaved float32 samples in [-1, 1].
type Buffer struct {
	PTS        time.Duration
	SampleRate int
	Channels   int
	Layout     Layout    // speaker positions; 0 = DefaultLayout(Channels)
	Data       []float32 // len = frames * Channels
}

// Frames returns the number of sample frames.
func (b *Buffer) Frames() int {
	if b == nil || b.Channels <= 0 {
		return 0
	}
	return len(b.Data) / b.Channels
}

// Duration of the buffer.
func (b *Buffer) Duration() time.Duration {
	if b == nil || b.SampleRate <= 0 {
		return 0
	}
	return time.Duration(int64(b.Frames()) * int64(time.Second) / int64(b.SampleRate))
}

// Decoder decodes one audio track; used by a single goroutine, must not
// panic on hostile input.
type Decoder interface {
	// Configure sets the codec configuration (media.Track.Config) and the
	// container's sample rate / channel count (0 when unknown). The decoder
	// reports the actual output format in each Buffer.
	Configure(cfg []byte, sampleRate, channels int) error
	// Decode decodes one sample. It may return nil with no error (decoder
	// priming, e.g. the first Opus pre-skip or AAC/MP3 encoder delay).
	// Output PTS is the sample's PTS adjusted for trimmed priming.
	// The returned Buffer and its Data slice may be reused by the decoder
	// and stay valid only until the next Decode, Conceal, Flush, Configure
	// or Close call; callers that retain them must copy.
	Decode(s media.Sample) (*Buffer, error)
	// Flush resets inter-sample state (before a seek).
	Flush()
	Close()
}

// Factory creates a decoder.
type Factory func() Decoder

var (
	mu    sync.RWMutex
	codec = map[string]Factory{}
)

// Register makes a decoder available for a canonical codec name
// (media.CodecOpus, media.CodecAAC, ...).
func Register(name string, f Factory) {
	mu.Lock()
	codec[name] = f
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

// Layout is a bit set of speaker positions (WAVE channel mask semantics).
// Interleaved channels appear in increasing bit order.
type Layout uint32

// Speaker positions (WAVEFORMATEXTENSIBLE dwChannelMask bits).
const (
	FrontLeft          Layout = 1 << 0
	FrontRight         Layout = 1 << 1
	FrontCenter        Layout = 1 << 2
	LowFrequency       Layout = 1 << 3
	BackLeft           Layout = 1 << 4
	BackRight          Layout = 1 << 5
	FrontLeftOfCenter  Layout = 1 << 6
	FrontRightOfCenter Layout = 1 << 7
	BackCenter         Layout = 1 << 8
	SideLeft           Layout = 1 << 9
	SideRight          Layout = 1 << 10
)

// Common layouts.
const (
	LayoutMono     = FrontCenter
	LayoutStereo   = FrontLeft | FrontRight
	Layout2_1      = LayoutStereo | LowFrequency
	LayoutSurround = LayoutStereo | FrontCenter
	LayoutQuad     = LayoutStereo | BackLeft | BackRight
	Layout5_0      = LayoutStereo | FrontCenter | SideLeft | SideRight
	Layout5_1      = Layout5_0 | LowFrequency
	Layout5_1Back  = LayoutStereo | FrontCenter | LowFrequency | BackLeft | BackRight
	Layout6_1      = Layout5_1 | BackCenter
	Layout7_1      = Layout5_1 | BackLeft | BackRight
)

// Count returns the number of speakers in l.
func (l Layout) Count() int {
	n := 0
	for v := uint32(l); v != 0; v &= v - 1 {
		n++
	}
	return n
}

// DefaultLayout returns the layout used for n channels when a stream does
// not say otherwise (Vorbis I / Opus family 1 conventions mapped to WAVE
// order); 0 for n outside 1..8.
func DefaultLayout(n int) Layout {
	switch n {
	case 1:
		return LayoutMono
	case 2:
		return LayoutStereo
	case 3:
		return LayoutSurround
	case 4:
		return LayoutQuad
	case 5:
		return Layout5_0
	case 6:
		return Layout5_1
	case 7:
		return Layout6_1
	case 8:
		return Layout7_1
	}
	return 0
}

// LayoutOf returns b.Layout, or DefaultLayout(b.Channels) when the layout
// is unset or inconsistent with the channel count.
func (b *Buffer) LayoutOf() Layout {
	if b.Layout != 0 && b.Layout.Count() == b.Channels {
		return b.Layout
	}
	return DefaultLayout(b.Channels)
}

// Concealer is optionally implemented by decoders that can synthesise
// audio for a lost or undecodable sample (Opus PLC). The pipeline calls
// it instead of leaving a gap when Decode fails or a sample is missing.
// The returned Buffer and its Data slice follow the same ownership rules
// as Decoder.Decode (valid until the next decoder call).
type Concealer interface {
	Conceal(d time.Duration) (*Buffer, error)
}

// CodecDelaySetter is implemented by decoders that trim a container's
// codec delay (media.Track.CodecDelay: Matroska CodecDelay, MP4 Opus
// pre-skip, iTunSMPT/edit-list encoder delay) from the start of the
// output and again after every Flush (all ours but Vorbis, which never
// has one). The pipeline calls it before Configure. Trimmed output keeps
// its timing: Buffer.PTS is the sample's PTS plus the trimmed duration.
type CodecDelaySetter interface {
	SetCodecDelay(d time.Duration)
}

// Errors returned by decoders; they wrap the media package's sentinels so
// errors.Is(err, media.ErrInvalid) works too.
var (
	// ErrCorrupt marks undecodable input; the decoder stays usable for
	// the next sample.
	ErrCorrupt = fmt.Errorf("audio: corrupt data: %w", media.ErrInvalid)
	// ErrUnsupported marks a valid stream using a feature or codec we do
	// not implement.
	ErrUnsupported = fmt.Errorf("audio: %w", media.ErrUnsupported)
	// ErrNotConfigured is returned by Decode before a successful Configure.
	ErrNotConfigured = errors.New("audio: decoder not configured")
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
//	func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
//		defer audio.Guard(&err, func() { b = nil; d.Flush() })
//		...
//	}
//
// A recovered panic becomes an ErrCorrupt error and onPanic restores a
// consistent state. It must be the deferred function itself (defer
// audio.Guard(...)), not called from another deferred closure.
func Guard(err *error, onPanic func()) {
	if r := recover(); r != nil {
		if onPanic != nil {
			onPanic()
		}
		*err = fmt.Errorf("%w: internal error: %v", ErrCorrupt, r)
	}
}

// maxDurationFrames caps DurationFrames: far beyond any packet or codec
// delay (12 h at 48 kHz), and it fits in an int on 32-bit platforms.
const maxDurationFrames = 1<<31 - 1

// DurationFrames converts a container duration (DiscardPadding,
// CodecDelay) to a frame count at rate, rounded to nearest. Hostile
// durations cannot overflow: the result is clamped to [0, 2^31-1], and
// non-positive durations or rates give 0.
func DurationFrames(d time.Duration, rate int) int {
	if d <= 0 || rate <= 0 {
		return 0
	}
	r := int64(rate)
	sec, rem := int64(d/time.Second), int64(d%time.Second)
	if sec >= maxDurationFrames/r {
		return maxDurationFrames
	}
	n := sec*r + (rem*r+int64(time.Second)/2)/int64(time.Second)
	return int(min(n, maxDurationFrames))
}
