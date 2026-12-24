// Package hwtest provides a fake hw.Backend for tests of the hardware
// codec layer and of its users (media pipeline, WebRTC senders and
// receivers). Its H.264 encoder writes lossless I_PCM streams
// (h264.PCMWriter), which every conforming decoder reconstructs exactly,
// and its decoder reconstructs them, so a round trip through the fake (or
// through a real OS decoder) must return the input pixels.
package hwtest

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
)

// Backend is a configurable fake.
type Backend struct {
	ID   string
	Caps []hw.Capability
	// FailOpen makes NewDecoder/NewEncoder fail with ErrUnsupported.
	FailOpen bool
	// FailDecode makes every Decode fail with ErrUnsupported.
	FailDecode bool
	// FailEncodeAfter makes Encode fail after n successful frames (0 = never).
	FailEncodeAfter int

	mu       sync.Mutex
	lastCfg  hw.DecoderConfig
	Decoders atomic.Int32 // opened
	Encoders atomic.Int32
	Frames   atomic.Int32 // decoded
}

// H264Caps returns decode and encode capabilities for H.264 (profiles 66,
// 77, 100) of the given acceleration and framing.
func H264Caps(a hw.Accel, f hw.Framing) []hw.Capability {
	return []hw.Capability{
		{Codec: media.CodecH264, Accel: a, Profiles: []int{66, 77, 100}, MaxWidth: 4096, MaxHeight: 4096, Framing: f},
		{Codec: media.CodecH264, Encode: true, Accel: a, Profiles: []int{66}, MaxWidth: 4096, MaxHeight: 4096,
			MaxTemporalLayers: 1, SliceSizeLimit: false, LowLatency: true},
	}
}

func (b *Backend) Name() string                    { return b.ID }
func (b *Backend) Probe() ([]hw.Capability, error) { return b.Caps, nil }

func (b *Backend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	if b.FailOpen {
		return nil, fmt.Errorf("%w: fake open failure", video.ErrUnsupported)
	}
	if cfg.Codec != media.CodecH264 {
		return nil, video.ErrUnsupported
	}
	b.Decoders.Add(1)
	b.mu.Lock()
	b.lastCfg = cfg
	b.mu.Unlock()
	return &decoder{b: b}, nil
}

// LastDecoderConfig is the configuration of the last decoder opened.
func (b *Backend) LastDecoderConfig() hw.DecoderConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastCfg
}

func (b *Backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	if b.FailOpen {
		return nil, fmt.Errorf("%w: fake open failure", video.ErrUnsupported)
	}
	b.Encoders.Add(1)
	return &Encoder{failAfter: b.FailEncodeAfter}, nil
}

type decoder struct {
	b *Backend
}

func (d *decoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	if d.b.FailDecode {
		return nil, fmt.Errorf("%w: fake decode failure", video.ErrUnsupported)
	}
	a := au.H264
	if a == nil {
		return nil, errors.New("hwtest: no parsed access unit")
	}
	w, h := a.SPS.Size()
	f, err := hw.NewFrame(w, h, au.PTS)
	if err != nil {
		return nil, err
	}
	if !h264.DecodePCM(a, f.Y, f.U, f.V, f.YStride, f.UVStride) {
		// Not a PCM stream: produce a grey picture of the right size.
		for i := range f.Y {
			f.Y[i] = 128
		}
		for i := range f.U {
			f.U[i], f.V[i] = 128, 128
		}
	}
	d.b.Frames.Add(1)
	return []*video.Frame{f}, nil
}

func (d *decoder) Drain() []*video.Frame { return nil }
func (d *decoder) Reset()                {}
func (d *decoder) Close()                {}

// Encoder is a lossless I_PCM H.264 encoder (implements video.Encoder).
type Encoder struct {
	cfg       video.EncoderConfig
	w         *h264.PCMWriter
	out       video.EncodedFrame
	buf       []byte
	n         int
	failAfter int
	Rates     [2]float64 // last SetRates (bps, fps)
}

// NewEncoder returns a standalone PCM encoder.
func NewEncoder() *Encoder { return &Encoder{} }

func (e *Encoder) Configure(c video.EncoderConfig) error {
	if c.Width%2 != 0 || c.Height%2 != 0 {
		return video.ErrUnsupported
	}
	e.cfg = c
	e.w = &h264.PCMWriter{W: c.Width, H: c.Height}
	e.n = 0
	return nil
}

func (e *Encoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	if err := video.CheckI420(f, e.cfg.Width, e.cfg.Height); err != nil {
		return nil, err
	}
	if e.failAfter > 0 && e.n >= e.failAfter {
		return nil, fmt.Errorf("%w: fake encoder failure", video.ErrCorrupt)
	}
	key := forceKey || e.n == 0
	e.buf = e.w.AppendAccessUnit(e.buf[:0], f.Y, f.U, f.V, f.YStride, f.UVStride, key)
	e.n++
	e.out = video.EncodedFrame{Data: e.buf, Key: key, PTS: f.PTS, Width: e.cfg.Width, Height: e.cfg.Height}
	return &e.out, nil
}

func (e *Encoder) SetRates(bitrate int, fps float64) { e.Rates = [2]float64{float64(bitrate), fps} }
func (e *Encoder) Close()                            {}
