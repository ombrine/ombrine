package audio

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"browser/media"
)

// EncoderConfig configures an audio encoder (WebRTC send side).
type EncoderConfig struct {
	SampleRate int // input rate in Hz
	Channels   int // input channels (1 or 2)
	Bitrate    int // target bits/s; 0 = codec default
	Voice      bool
	// FrameDuration is the duration of one Encode call (10, 20, 40 or
	// 60 ms for Opus; 0 = 20 ms).
	FrameDuration time.Duration
	FEC, DTX, CBR bool
	// ExpectedLossPercent tunes in-band FEC (0..100).
	ExpectedLossPercent int
	// Complexity is 1..10; 0 (or out of range) means the codec default
	// (Opus: 9, as libwebrtc uses on desktop).
	Complexity int
	// MaxBandwidthHz caps the coded audio bandwidth (0 = no cap).
	MaxBandwidthHz int
}

// Frames returns the samples per channel in one frame for c.
func (c EncoderConfig) Frames() int {
	d := c.FrameDuration
	if d <= 0 {
		d = 20 * time.Millisecond
	}
	if c.SampleRate <= 0 || c.SampleRate > media.MaxSampleRate || d > time.Second {
		return 0
	}
	return int(int64(c.SampleRate) * int64(d) / int64(time.Second))
}

// Encoder encodes PCM into codec frames; used by one goroutine at a time.
// PCM is interleaved float32 in [-1, 1] (the Buffer convention); values
// outside the range, NaNs and infinities must not panic.
type Encoder interface {
	Configure(c EncoderConfig) error
	// Encode encodes exactly one frame (Frames() samples per channel)
	// into dst and returns its length; n <= 2 means DTX (send nothing).
	Encode(pcm []float32, dst []byte) (n int, err error)
	SetBitrate(bps int)
	SetExpectedLoss(percent int)
	Lookahead() int // samples at the input rate
	Close()
}

// ErrNoEncoder is returned by NewEncoder for an unregistered codec.
var ErrNoEncoder = errors.New("audio: no encoder for codec")

var (
	encMu    sync.RWMutex
	encCodec = map[string]func() Encoder{}
)

// RegisterEncoder makes an encoder available for a canonical codec name
// (media.CodecOpus, "pcmu", "pcma", "g722").
func RegisterEncoder(codec string, f func() Encoder) {
	encMu.Lock()
	encCodec[codec] = f
	encMu.Unlock()
}

// NewEncoder returns a new encoder for codec.
func NewEncoder(codec string) (Encoder, error) {
	encMu.RLock()
	f := encCodec[codec]
	encMu.RUnlock()
	if f == nil {
		return nil, fmt.Errorf("%w %q", ErrNoEncoder, codec)
	}
	return f(), nil
}

// EncoderCodecs lists codecs with a registered encoder.
func EncoderCodecs() []string {
	encMu.RLock()
	defer encMu.RUnlock()
	s := make([]string, 0, len(encCodec))
	for k := range encCodec {
		s = append(s, k)
	}
	sort.Strings(s)
	return s
}
