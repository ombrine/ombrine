package ptypes

import (
	"errors"
	"time"
)

// AudioConfig requests a playback stream.
type AudioConfig struct {
	SampleRate int // Hz, 8000..192000
	Channels   int // 1..8, WAVE/SMPTE order (FL FR FC LFE BL BR ...)
	// ChannelMask is the WAVEFORMATEXTENSIBLE dwChannelMask of the
	// interleaved channels (same bits as media/codec/audio.Layout); 0
	// means the default for Channels: mono=FC, 2=FL FR, 3=+FC, 4=FL FR
	// BL BR, 5=FL FR FC SL SR, 6=+LFE, 7=+BC, 8=FL FR FC LFE BL BR SL SR.
	ChannelMask uint32
	// Name labels the stream in the system mixer ("browser-go", a page
	// title, ...). Empty means a default.
	Name string
	// TargetLatency is the desired buffer between Write and the speaker;
	// 0 picks the backend default (about 100 ms). Backends clamp it.
	TargetLatency time.Duration
}

// AudioStream is one playback stream to the system mixer. Samples are
// interleaved float32 in the configured format (backends convert to what
// the device wants). All methods are goroutine-safe; typically one
// goroutine writes while another reads the clock.
type AudioStream interface {
	// Write queues interleaved samples (len(p) a multiple of Channels,
	// else (0, ErrAudioFormat)). It blocks until all of p is queued, the
	// stream is closed, or the connection/device fails; n counts samples
	// consumed. While paused, Write blocks once the buffer is full. After
	// Close, Write and Err return ErrAudioClosed.
	Write(p []float32) (n int, err error)
	// Writable returns how many frames Write would accept without
	// blocking.
	Writable() int
	// Position returns the number of frames played out (reached the
	// device, as best the backend can tell) and the time that count was
	// valid. A/V sync: clock = framesPlayed/rate + (now - at) while
	// playing. The count is monotonic: Flush does not reset it.
	Position() (framesPlayed int64, at time.Time)
	// Latency returns the current delay from Write to the speaker for the
	// next sample written (buffered frames plus device latency).
	Latency() time.Duration
	// Pause stops playback (cork), keeping queued samples; Resume restarts
	// it. Position does not advance while paused.
	Pause() error
	Resume() error
	// Flush discards queued, not yet played samples (seek).
	Flush() error
	// Drain blocks until every queued sample has been played (end of
	// stream) or the stream is closed.
	Drain() error
	// Close stops playback and releases the stream; pending Write and
	// Drain calls return ErrAudioClosed.
	Close() error
	// Done is closed when the stream ends: Close, server/device loss
	// (Err then reports why). The pipeline reopens on device loss.
	Done() <-chan struct{}
	Err() error
	// Config returns the stream's format.
	Config() AudioConfig
}

// Audio errors.
var (
	// ErrNoAudio means no audio output is available (no server, no
	// device); callers fall back to a silent clock-driven stream.
	ErrNoAudio = errors.New("platform: no audio output available")
	// ErrAudioClosed is returned by operations on a closed stream.
	ErrAudioClosed = errors.New("platform: audio stream closed")
	// ErrAudioLost means the server or device went away.
	ErrAudioLost = errors.New("platform: audio device lost")
	// ErrAudioFormat means the requested format is out of range.
	ErrAudioFormat = errors.New("platform: unsupported audio format")
)

// Bounds on AudioConfig.
const (
	AudioMinRate     = 8000
	AudioMaxRate     = 192000
	AudioMaxChannels = 8
)

// ValidAudioConfig checks c's ranges.
func ValidAudioConfig(c AudioConfig) error {
	if c.SampleRate < AudioMinRate || c.SampleRate > AudioMaxRate || c.Channels < 1 || c.Channels > AudioMaxChannels {
		return ErrAudioFormat
	}
	return nil
}

// DefaultChannelMask returns the WAVE channel mask used for n channels
// when AudioConfig.ChannelMask is 0 (0 for n outside 1..8).
func DefaultChannelMask(n int) uint32 {
	const (
		fl, fr, fc, lfe, bl, br = 1 << 0, 1 << 1, 1 << 2, 1 << 3, 1 << 4, 1 << 5
		bc, sl, sr              = 1 << 8, 1 << 9, 1 << 10
	)
	switch n {
	case 1:
		return fc
	case 2:
		return fl | fr
	case 3:
		return fl | fr | fc
	case 4:
		return fl | fr | bl | br
	case 5:
		return fl | fr | fc | sl | sr
	case 6:
		return fl | fr | fc | lfe | sl | sr
	case 7:
		return fl | fr | fc | lfe | bc | sl | sr
	case 8:
		return fl | fr | fc | lfe | bl | br | sl | sr
	}
	return 0
}

// EffectiveChannelMask returns c.ChannelMask when it has exactly
// c.Channels bits set, else DefaultChannelMask(c.Channels).
func (c AudioConfig) EffectiveChannelMask() uint32 {
	n := 0
	for v := c.ChannelMask; v != 0; v &= v - 1 {
		n++
	}
	if c.ChannelMask != 0 && n == c.Channels {
		return c.ChannelMask
	}
	return DefaultChannelMask(c.Channels)
}
