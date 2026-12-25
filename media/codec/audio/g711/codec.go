package g711

import (
	"errors"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// Codec names (RTP encoding names PCMU and PCMA, lower-cased like the
// media.Codec* constants).
const (
	CodecPCMU = "pcmu"
	CodecPCMA = "pcma"
)

// ErrConfig is returned for unsupported formats.
var ErrConfig = errors.New("g711: unsupported configuration")

func init() {
	audio.RegisterEncoder(CodecPCMU, func() audio.Encoder { return &Encoder{aLaw: false} })
	audio.RegisterEncoder(CodecPCMA, func() audio.Encoder { return &Encoder{aLaw: true} })
	audio.Register(CodecPCMU, func() audio.Decoder { return &Decoder{aLaw: false} })
	audio.Register(CodecPCMA, func() audio.Decoder { return &Decoder{aLaw: true} })
}

// Encoder is the audio.Encoder for PCMU/PCMA: 8 kHz mono, one byte per
// sample, no look-ahead, no DTX (pair with package cn for comfort noise).
type Encoder struct {
	aLaw  bool
	frame int
}

// NewEncoder returns an encoder; aLaw selects PCMA instead of PCMU.
func NewEncoder(aLaw bool) *Encoder { return &Encoder{aLaw: aLaw} }

// Configure accepts 8 kHz mono and frame durations from 1 to 120 ms that
// are a whole number of samples (default 20 ms; at least 8 bytes, since
// audio.Encoder reads n <= 2 as DTX).
func (e *Encoder) Configure(c audio.EncoderConfig) error {
	if c.SampleRate != 8000 || c.Channels != 1 {
		return ErrConfig
	}
	d := c.FrameDuration
	if d <= 0 {
		d = 20 * time.Millisecond
	}
	if d < time.Millisecond || d > 120*time.Millisecond || d%(125*time.Microsecond) != 0 {
		return ErrConfig
	}
	e.frame = c.Frames()
	return nil
}

// Encode compresses one frame; it returns the number of bytes (equal to
// the frame's sample count).
func (e *Encoder) Encode(pcm []float32, dst []byte) (int, error) {
	if e.frame == 0 || len(pcm) != e.frame {
		return 0, ErrConfig
	}
	if len(dst) < e.frame {
		return 0, errors.New("g711: output buffer too small")
	}
	if e.aLaw {
		return EncodeALawFloat(dst, pcm), nil
	}
	return EncodeMuLawFloat(dst, pcm), nil
}

// SetBitrate is a no-op (64 kbit/s fixed).
func (e *Encoder) SetBitrate(int) {}

// SetExpectedLoss is a no-op.
func (e *Encoder) SetExpectedLoss(int) {}

// Lookahead is 0.
func (e *Encoder) Lookahead() int { return 0 }

// Close is a no-op.
func (e *Encoder) Close() {}

// Decoder is the audio.Decoder for PCMU/PCMA payloads.
type Decoder struct {
	aLaw     bool
	rate, ch int
}

// NewDecoder returns a decoder; aLaw selects PCMA instead of PCMU.
func NewDecoder(aLaw bool) *Decoder { return &Decoder{aLaw: aLaw} }

// Configure sets the format; 0 means 8000 Hz / mono.
func (d *Decoder) Configure(_ []byte, sampleRate, channels int) error {
	if sampleRate == 0 {
		sampleRate = 8000
	}
	if channels == 0 {
		channels = 1
	}
	if sampleRate < 4000 || sampleRate > 192000 || channels < 1 || channels > 8 {
		return ErrConfig
	}
	d.rate, d.ch = sampleRate, channels
	return nil
}

// Decode expands one payload (interleaved when multichannel); trailing
// bytes that do not form a whole sample frame are ignored.
func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, nil)
	if d.rate == 0 {
		d.Configure(nil, 0, 0)
	}
	if len(s.Data) > media.MaxSampleSize {
		return nil, media.ErrTooLarge
	}
	n := len(s.Data) / d.ch * d.ch
	if n == 0 {
		return nil, nil
	}
	out := make([]float32, n)
	if d.aLaw {
		DecodeALawFloat(out, s.Data[:n])
	} else {
		DecodeMuLawFloat(out, s.Data[:n])
	}
	return &audio.Buffer{PTS: s.PTS, SampleRate: d.rate, Channels: d.ch, Data: out}, nil
}

// Flush is a no-op (G.711 is stateless).
func (d *Decoder) Flush() {}

// Close is a no-op.
func (d *Decoder) Close() {}
