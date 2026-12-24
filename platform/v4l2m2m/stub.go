//go:build !(linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64))

package v4l2m2m

import (
	"time"

	"browser/media/codec/video"
)

// Probe returns nothing: V4L2 is Linux-only.
func Probe() []Device { return []Device{} }

// Decoder is unavailable on this platform.
type Decoder struct{}

// OpenDecoder returns ErrUnavailable.
func OpenDecoder(dev string, codec Codec, opts DecoderOptions) (*Decoder, error) {
	return nil, ErrUnavailable
}

func (d *Decoder) Decode(sample []byte, pts time.Duration, key bool) ([]*video.Frame, error) {
	return nil, ErrUnavailable
}
func (d *Decoder) Flush() []*video.Frame { return nil }
func (d *Decoder) Reset()                {}
func (d *Decoder) Close()                {}

// Encoder is unavailable on this platform.
type Encoder struct{}

// OpenEncoder returns ErrUnavailable.
func OpenEncoder(dev string, codec Codec, cfg video.EncoderConfig) (*Encoder, error) {
	return nil, ErrUnavailable
}

func (e *Encoder) Configure(c video.EncoderConfig) error { return ErrUnavailable }
func (e *Encoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	return nil, ErrUnavailable
}
func (e *Encoder) SetRates(bitrate int, fps float64)     {}
func (e *Encoder) Drain() ([]*video.EncodedFrame, error) { return nil, ErrUnavailable }
func (e *Encoder) Close()                                {}

var _ video.Encoder = (*Encoder)(nil)
