package g722

import (
	"errors"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

// CodecG722 is the codec name (RTP encoding name G722, lower-cased like
// the media.Codec* constants).
const CodecG722 = "g722"

// ErrConfig is returned for unsupported formats.
var ErrConfig = errors.New("g722: unsupported configuration")

func init() {
	audio.RegisterEncoder(CodecG722, func() audio.Encoder { return &AudioEncoder{} })
	audio.Register(CodecG722, func() audio.Decoder { return &AudioDecoder{} })
}

// AudioEncoder is the audio.Encoder for G.722 at 64 kbit/s: 16 kHz mono
// input, one byte per two samples (RTP timestamps still advance at 8000
// Hz per RFC 3551).
type AudioEncoder struct {
	enc   Encoder
	frame int
}

// Configure accepts 16 kHz mono and frame durations from 1 to 120 ms in
// steps of 125 us (default 20 ms = 160 bytes).
func (e *AudioEncoder) Configure(c audio.EncoderConfig) error {
	if c.SampleRate != 16000 || c.Channels != 1 {
		return ErrConfig
	}
	d := c.FrameDuration
	if d <= 0 {
		d = 20 * time.Millisecond
	}
	if d < time.Millisecond || d > 120*time.Millisecond || d%(125*time.Microsecond) != 0 {
		return ErrConfig
	}
	e.enc.Reset()
	e.frame = c.Frames()
	return nil
}

// Encode codes one frame and returns its length (frame samples / 2).
func (e *AudioEncoder) Encode(pcm []float32, dst []byte) (int, error) {
	if e.frame == 0 || len(pcm) != e.frame {
		return 0, ErrConfig
	}
	if len(dst) < e.frame/2 {
		return 0, errors.New("g722: output buffer too small")
	}
	return e.enc.EncodeFloat(dst, pcm), nil
}

// SetBitrate is a no-op (64 kbit/s; modes 2/3 are decoder-side only).
func (e *AudioEncoder) SetBitrate(int) {}

// SetExpectedLoss is a no-op.
func (e *AudioEncoder) SetExpectedLoss(int) {}

// Lookahead is 0 (the QMF delay is not look-ahead).
func (e *AudioEncoder) Lookahead() int { return 0 }

// Close is a no-op.
func (e *AudioEncoder) Close() {}

// AudioDecoder is the audio.Decoder for G.722 payloads (mode 1): each
// byte yields two 16 kHz samples. State carries across samples; Flush
// resets it (as after a seek or SSRC change).
type AudioDecoder struct {
	dec    Decoder
	inited bool
}

// Configure accepts sampleRate 0/8000/16000 (RTP signals 8000) and mono.
func (d *AudioDecoder) Configure(_ []byte, sampleRate, channels int) error {
	if (sampleRate != 0 && sampleRate != 8000 && sampleRate != 16000) || channels > 1 {
		return ErrConfig
	}
	d.dec.Reset()
	d.dec.SetMode(Mode1)
	d.inited = true
	return nil
}

// Decode decodes one payload into 16 kHz mono PCM.
func (d *AudioDecoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, d.dec.Reset)
	if !d.inited {
		d.Configure(nil, 0, 0)
	}
	if len(s.Data) > media.MaxSampleSize {
		return nil, media.ErrTooLarge
	}
	if len(s.Data) == 0 {
		return nil, nil
	}
	out := make([]float32, 2*len(s.Data))
	d.dec.DecodeFloat(out, s.Data)
	return &audio.Buffer{PTS: s.PTS, SampleRate: 16000, Channels: 1, Data: out}, nil
}

// Flush resets the ADPCM and QMF state.
func (d *AudioDecoder) Flush() { d.dec.Reset() }

// Close is a no-op.
func (d *AudioDecoder) Close() {}
