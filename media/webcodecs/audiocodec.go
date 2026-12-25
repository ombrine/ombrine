package webcodecs

import (
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/pcm"
	"browser/media/codec/audio/resample"
)

// AudioDecoderConfig is a validated AudioDecoderConfig.
type AudioDecoderConfig struct {
	Codec       AudioCodec
	SampleRate  int
	Channels    int
	Description []byte
}

// DecodedAudio is one output of an AudioDecoder.
type DecodedAudio struct {
	Audio     *Audio
	Timestamp int64
}

// AudioDecoder drives one audio.Decoder (one goroutine at a time).
type AudioDecoder struct {
	dec audio.Decoder
	cfg AudioDecoderConfig
}

// Configure creates the decoder (errors wrap ErrConfig).
func (d *AudioDecoder) Configure(c AudioDecoderConfig) error {
	d.Close()
	if !AudioDecoderSupported(c.Codec, c.SampleRate, c.Channels) || !AudioDescriptionOK(c.Codec, c.Channels, len(c.Description)) {
		return fmt.Errorf("%w: %s", ErrConfig, c.Codec.String)
	}
	name, desc := c.Codec.Codec, c.Description
	switch c.Codec.Codec {
	case "alaw", "ulaw", "pcm":
		var enc pcm.Encoding
		switch c.Codec.Codec + c.Codec.PCM {
		case "alaw":
			enc = pcm.ALaw
		case "ulaw":
			enc = pcm.MuLaw
		case "pcmu8":
			enc = pcm.U8
		case "pcms16":
			enc = pcm.S16LE
		case "pcms24":
			enc = pcm.S24LE
		case "pcms32":
			enc = pcm.S32LE
		case "pcmf32":
			enc = pcm.F32LE
		}
		name = media.CodecPCM
		desc = pcm.Format{Encoding: enc, Channels: c.Channels}.Encode()
	}
	dec := audio.New(name)
	if dec == nil {
		return fmt.Errorf("%w: no decoder for %s", ErrConfig, c.Codec.String)
	}
	if err := safeAudio(func() error { return dec.Configure(desc, c.SampleRate, c.Channels) }); err != nil {
		dec.Close()
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	d.dec, d.cfg = dec, c
	return nil
}

func safeAudio(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("codec panic: %v", r)
		}
	}()
	return fn()
}

// Decode decodes one chunk (errors wrap ErrDecode).
func (d *AudioDecoder) Decode(c Chunk) (*DecodedAudio, error) {
	if d.dec == nil {
		return nil, fmt.Errorf("%w: not configured", ErrDecode)
	}
	if len(c.Data) > media.MaxSampleSize {
		return nil, fmt.Errorf("%w: chunk too large", ErrDecode)
	}
	var b *audio.Buffer
	err := safeAudio(func() error {
		var err error
		b, err = d.dec.Decode(c.sample())
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecode, err)
	}
	if b == nil || b.Frames() == 0 || b.Channels <= 0 || b.SampleRate <= 0 {
		return nil, nil
	}
	a := AudioFromFloat(b.Data, b.Channels, b.SampleRate)
	if a == nil {
		return nil, nil
	}
	return &DecodedAudio{Audio: a, Timestamp: int64(b.PTS / time.Microsecond)}, nil
}

// Flush resets inter-chunk state.
func (d *AudioDecoder) Flush() {
	if d.dec != nil {
		_ = safeAudio(func() error { d.dec.Flush(); return nil })
	}
}

// Close releases the decoder.
func (d *AudioDecoder) Close() {
	if d.dec != nil {
		_ = safeAudio(func() error { d.dec.Close(); return nil })
		d.dec = nil
	}
}

// AudioEncoderConfig is a validated AudioEncoderConfig (Opus).
type AudioEncoderConfig struct {
	Codec        AudioCodec
	SampleRate   int
	Channels     int
	Bitrate      int // 0: default
	ConstantRate bool
	// Opus options
	FrameDuration time.Duration // 0: 20 ms
	Complexity    int           // 0: default
	PacketLoss    int
	FEC, DTX      bool
	Voice         bool
}

// EncodedAudio is one output of an AudioEncoder.
type EncodedAudio struct {
	Data        []byte
	Timestamp   int64
	Duration    int64
	Description []byte
}

// AudioEncoder encodes AudioData into Opus packets: input is resampled to
// 48 kHz, buffered into frames of the configured duration (frame
// durations Opus does not code in one frame, such as 7.5 ms, are coded
// as the largest frame size that divides them), and timestamps follow the
// first input's timestamp plus the samples consumed.
type AudioEncoder struct {
	enc     audio.Encoder
	cfg     AudioEncoderConfig
	rs      *resample.Resampler
	buf     []float32 // interleaved 48 kHz samples waiting for a frame
	frame   int       // samples per channel per Encode
	start   int64     // timestamp of buf[0] (µs)
	started bool
	out     []byte
	mu      sync.Mutex
	head    []byte
	sent    bool
}

// OpusRate is the rate Opus is encoded at.
const OpusRate = 48000

// Configure creates the encoder (errors wrap ErrConfig).
func (e *AudioEncoder) Configure(c AudioEncoderConfig) error {
	e.Close()
	if !AudioEncoderSupported(c.Codec, c.SampleRate, c.Channels) {
		return fmt.Errorf("%w: %s", ErrConfig, c.Codec.String)
	}
	enc, err := audio.NewEncoder(media.CodecOpus)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	fd := c.FrameDuration
	if fd <= 0 {
		fd = 20 * time.Millisecond
	}
	// largest Opus frame size dividing the requested duration
	code := 2500 * time.Microsecond
	for _, d := range []time.Duration{60, 40, 20, 10, 5} {
		if d*time.Millisecond <= fd && fd%(d*time.Millisecond) == 0 {
			code = d * time.Millisecond
			break
		}
	}
	ec := audio.EncoderConfig{SampleRate: OpusRate, Channels: c.Channels, Bitrate: c.Bitrate, FrameDuration: code,
		CBR: c.ConstantRate, FEC: c.FEC, DTX: c.DTX, ExpectedLossPercent: c.PacketLoss, Complexity: c.Complexity, Voice: c.Voice}
	if err := safeAudio(func() error { return enc.Configure(ec) }); err != nil {
		enc.Close()
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	e.enc, e.cfg, e.frame = enc, c, ec.Frames()
	if c.SampleRate != OpusRate {
		if e.rs = resample.New(c.Channels, c.SampleRate, OpusRate); e.rs == nil {
			enc.Close()
			e.enc = nil
			return fmt.Errorf("%w: sample rate %d", ErrConfig, c.SampleRate)
		}
	}
	e.out = make([]byte, 4000)
	head := opusHead(c.Channels, c.SampleRate, enc.Lookahead())
	e.mu.Lock()
	e.head = head
	e.sent = false
	e.mu.Unlock()
	return nil
}

// opusHead builds the OpusHead description (RFC 7845 5.1).
func opusHead(channels, inputRate, preSkip int) []byte {
	b := make([]byte, 19)
	copy(b, "OpusHead")
	b[8] = 1
	b[9] = byte(channels)
	binary.LittleEndian.PutUint16(b[10:], uint16(max(0, min(preSkip, 0xffff))))
	binary.LittleEndian.PutUint32(b[12:], uint32(inputRate))
	return b
}

// Description returns the OpusHead record for the decoderConfig metadata
// once (first output); nil afterwards. Safe for concurrent calls with Configure.
func (e *AudioEncoder) Description() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sent {
		return nil
	}
	e.sent = true
	return append([]byte(nil), e.head...)
}

// Encode buffers data and returns the packets completed.
func (e *AudioEncoder) Encode(a *Audio, ts int64) ([]EncodedAudio, error) {
	if e.enc == nil {
		return nil, fmt.Errorf("%w: not configured", ErrDecode)
	}
	if a.Channels != e.cfg.Channels || int(a.SampleRate) != e.cfg.SampleRate {
		return nil, fmt.Errorf("%w: AudioData does not match the configuration", ErrDecode)
	}
	// Check the buffered-audio limit BEFORE Float32 conversion and upsampling
	// so a huge low-rate AudioData cannot force a multi-GB transient allocation.
	outFrames := int64(a.Frames)
	if e.rs != nil {
		outFrames = int64(e.rs.OutputFrames(a.Frames))
	}
	maxBuf := int64(60 * OpusRate * e.cfg.Channels)
	if outFrames < 0 || outFrames > maxBuf/int64(e.cfg.Channels) || int64(len(e.buf))+outFrames*int64(e.cfg.Channels) > maxBuf {
		return nil, fmt.Errorf("%w: too much buffered audio", ErrDecode)
	}
	pcmIn := a.Float32()
	if e.rs != nil {
		pcmIn = e.rs.Process(nil, pcmIn)
	}
	if !e.started {
		e.start, e.started = ts, true
	}
	if len(e.buf)+len(pcmIn) > 60*OpusRate*e.cfg.Channels {
		return nil, fmt.Errorf("%w: too much buffered audio", ErrDecode)
	}
	e.buf = append(e.buf, pcmIn...)
	return e.drain(false)
}

func (e *AudioEncoder) drain(pad bool) ([]EncodedAudio, error) {
	var out []EncodedAudio
	n := e.frame * e.cfg.Channels
	for len(e.buf) >= n || (pad && len(e.buf) > 0) {
		if len(e.buf) < n {
			e.buf = append(e.buf, make([]float32, n-len(e.buf))...)
		}
		var k int
		err := safeAudio(func() error {
			var err error
			k, err = e.enc.Encode(e.buf[:n], e.out)
			return err
		})
		if err != nil {
			return out, fmt.Errorf("%w: %v", ErrDecode, err)
		}
		dur := int64(e.frame) * 1e6 / OpusRate
		if k > 2 || !e.cfg.DTX {
			out = append(out, EncodedAudio{Data: append([]byte(nil), e.out[:k]...), Timestamp: e.start, Duration: dur, Description: e.Description()})
		}
		e.start += dur
		e.buf = append(e.buf[:0], e.buf[n:]...)
	}
	return out, nil
}

// Flush encodes the buffered samples (padded with silence) and restarts
// the timeline at the next input.
func (e *AudioEncoder) Flush() ([]EncodedAudio, error) {
	if e.enc == nil {
		return nil, nil
	}
	out, err := e.drain(true)
	e.started = false
	return out, err
}

// Reset drops buffered samples.
func (e *AudioEncoder) Reset() {
	e.buf = e.buf[:0]
	e.started = false
}

// Close releases the encoder.
func (e *AudioEncoder) Close() {
	if e.enc != nil {
		_ = safeAudio(func() error { e.enc.Close(); return nil })
		e.enc = nil
	}
	e.buf, e.started, e.rs = nil, false, nil
}
