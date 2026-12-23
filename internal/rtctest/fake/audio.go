package fake

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// AudioCodec is the codec name the fake audio decoder registers under.
const AudioCodec = "x-fake-audio"

// Encoded audio frame layout (big-endian):
//
//	0 "FKA1"
//	4 counter uint32
//	8 sample rate uint32
//	12 channels uint8
//	13 frame duration in 100 us units uint16
//	15 RMS level of the input, 0..255 uint8
//	16 header end, then padding to the bitrate's frame size
const audioHeaderLen = 16

var audioMagic = [4]byte{'F', 'K', 'A', '1'}

// AudioEncoder is a fake audio.Encoder. Silent input with DTX on yields
// n <= 2 (send nothing).
type AudioEncoder struct {
	mu       sync.Mutex
	rate     int
	channels int
	frame    time.Duration
	bitrate  int
	loss     int
	dtx      bool
	counter  uint32
}

// Setup configures the encoder: 48000 Hz, 1 or 2 channels, 10/20/40/60 ms.
func (e *AudioEncoder) Setup(rate, channels int, frame time.Duration, bitrate int, dtx bool) error {
	if rate <= 0 || rate > 192000 || channels < 1 || channels > 2 || frame < 2500*time.Microsecond || frame > 120*time.Millisecond {
		return fmt.Errorf("fake: audio config %d Hz %d ch %v: %w", rate, channels, frame, audio.ErrUnsupported)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rate, e.channels, e.frame, e.dtx = rate, channels, frame, dtx
	e.bitrate = bitrate
	if e.bitrate <= 0 {
		e.bitrate = 32000
	}
	return nil
}

var _ audio.Encoder = (*AudioEncoder)(nil)

// Configure implements audio.Encoder.
func (e *AudioEncoder) Configure(c audio.EncoderConfig) error {
	d := c.FrameDuration
	if d <= 0 {
		d = 20 * time.Millisecond
	}
	return e.Setup(c.SampleRate, c.Channels, d, c.Bitrate, c.DTX)
}

// FrameSamples returns the samples (frames x channels) Encode expects.
func (e *AudioEncoder) FrameSamples() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int(int64(e.rate)*int64(e.frame)/int64(time.Second)) * e.channels
}

// Encode encodes exactly one frame of interleaved pcm into dst.
func (e *AudioEncoder) Encode(pcm []float32, dst []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rate == 0 {
		return 0, fmt.Errorf("fake: not configured: %w", audio.ErrUnsupported)
	}
	want := int(int64(e.rate)*int64(e.frame)/int64(time.Second)) * e.channels
	if len(pcm) != want {
		return 0, fmt.Errorf("fake: got %d samples, want %d: %w", len(pcm), want, audio.ErrUnsupported)
	}
	var sum float64
	for _, v := range pcm {
		if v == v { // skip NaN
			sum += float64(v) * float64(v)
		}
	}
	rms := math.Sqrt(sum / float64(len(pcm)))
	n := e.counter
	e.counter++
	if e.dtx && rms < 1e-4 {
		if len(dst) < 1 {
			return 0, fmt.Errorf("fake: dst too small: %w", audio.ErrUnsupported)
		}
		dst[0] = 0
		return 1, nil
	}
	size := int(int64(e.bitrate) * int64(e.frame) / int64(time.Second) / 8)
	if size < audioHeaderLen {
		size = audioHeaderLen
	}
	if size > len(dst) {
		return 0, fmt.Errorf("fake: dst too small (%d < %d): %w", len(dst), size, audio.ErrUnsupported)
	}
	b := dst[:size]
	clear(b[audioHeaderLen:])
	copy(b, audioMagic[:])
	binary.BigEndian.PutUint32(b[4:], n)
	binary.BigEndian.PutUint32(b[8:], uint32(e.rate))
	b[12] = byte(e.channels)
	binary.BigEndian.PutUint16(b[13:], uint16(e.frame/(100*time.Microsecond)))
	lvl := rms * 255
	if lvl > 255 || lvl != lvl {
		lvl = 255
	}
	b[15] = byte(lvl)
	return size, nil
}

// SetBitrate sets the target bitrate.
func (e *AudioEncoder) SetBitrate(bps int) {
	e.mu.Lock()
	if bps > 0 {
		e.bitrate = bps
	}
	e.mu.Unlock()
}

// SetExpectedLoss records the expected loss percentage.
func (e *AudioEncoder) SetExpectedLoss(percent int) {
	e.mu.Lock()
	e.loss = percent
	e.mu.Unlock()
}

// Lookahead returns the codec look-ahead in samples (none).
func (e *AudioEncoder) Lookahead() int { return 0 }

// Close releases nothing.
func (e *AudioEncoder) Close() {}

// AudioHeader is the parsed header of a fake audio frame.
type AudioHeader struct {
	Counter    uint32
	SampleRate int
	Channels   int
	Duration   time.Duration
	Level      float64 // input RMS, 0..1
}

// ParseAudio parses a fake audio frame.
func ParseAudio(b []byte) (AudioHeader, error) {
	if len(b) < audioHeaderLen || [4]byte(b[:4]) != audioMagic {
		return AudioHeader{}, audio.Corruptf("fake: not a fake audio frame (%d bytes)", len(b))
	}
	h := AudioHeader{
		Counter:    binary.BigEndian.Uint32(b[4:]),
		SampleRate: int(binary.BigEndian.Uint32(b[8:])),
		Channels:   int(b[12]),
		Duration:   time.Duration(binary.BigEndian.Uint16(b[13:])) * 100 * time.Microsecond,
		Level:      float64(b[15]) / 255,
	}
	if h.SampleRate < 8000 || h.SampleRate > 192000 || h.Channels < 1 || h.Channels > 2 || h.Duration <= 0 || h.Duration > 120*time.Millisecond {
		return AudioHeader{}, audio.Corruptf("fake: bad audio header")
	}
	return h, nil
}

// AudioDecoder is a fake audio.Decoder: it outputs a 440 Hz sine of the
// encoded level for each frame, counts counter gaps, and conceals with
// silence (audio.Concealer).
type AudioDecoder struct {
	mu      sync.Mutex
	last    uint32
	started bool
	gaps    int
	frames  int
	phase   float64
	rate    int
	ch      int
}

var (
	_ audio.Decoder   = (*AudioDecoder)(nil)
	_ audio.Concealer = (*AudioDecoder)(nil)
)

// Configure implements audio.Decoder.
func (d *AudioDecoder) Configure(cfg []byte, sampleRate, channels int) error { return nil }

// Decode implements audio.Decoder.
func (d *AudioDecoder) Decode(s media.Sample) (*audio.Buffer, error) {
	h, err := ParseAudio(s.Data)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started && h.Counter > d.last+1 {
		d.gaps += int(h.Counter - d.last - 1)
	}
	d.started, d.last = true, h.Counter
	d.frames++
	d.rate, d.ch = h.SampleRate, h.Channels
	n := int(int64(h.SampleRate) * int64(h.Duration) / int64(time.Second))
	out := make([]float32, n*h.Channels)
	step := 2 * math.Pi * 440 / float64(h.SampleRate)
	for i := 0; i < n; i++ {
		v := float32(h.Level * math.Sqrt2 * math.Sin(d.phase))
		d.phase += step
		for c := 0; c < h.Channels; c++ {
			out[i*h.Channels+c] = v
		}
	}
	d.phase = math.Mod(d.phase, 2*math.Pi)
	return &audio.Buffer{PTS: s.PTS, SampleRate: h.SampleRate, Channels: h.Channels, Data: out}, nil
}

// Conceal implements audio.Concealer with silence.
func (d *AudioDecoder) Conceal(dur time.Duration) (*audio.Buffer, error) {
	d.mu.Lock()
	rate, ch := d.rate, d.ch
	d.mu.Unlock()
	if rate == 0 {
		rate, ch = 48000, 1
	}
	if dur <= 0 || dur > 120*time.Millisecond {
		return nil, audio.Corruptf("fake: conceal %v", dur)
	}
	n := int(int64(rate) * int64(dur) / int64(time.Second))
	return &audio.Buffer{SampleRate: rate, Channels: ch, Data: make([]float32, n*ch)}, nil
}

// Flush implements audio.Decoder.
func (d *AudioDecoder) Flush() {
	d.mu.Lock()
	d.started = false
	d.mu.Unlock()
}

// Close implements audio.Decoder.
func (d *AudioDecoder) Close() {}

// Stats returns frames decoded and counter gaps seen.
func (d *AudioDecoder) Stats() (frames, gaps int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.frames, d.gaps
}

// RegisterAudio registers the fake audio encoder and decoder under
// AudioCodec.
func RegisterAudio() {
	audio.Register(AudioCodec, func() audio.Decoder { return &AudioDecoder{} })
	audio.RegisterEncoder(AudioCodec, func() audio.Encoder { return &AudioEncoder{} })
}
