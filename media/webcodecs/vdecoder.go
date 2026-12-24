package webcodecs

import (
	"errors"
	"fmt"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// Chunk is an EncodedVideoChunk or EncodedAudioChunk's contents.
type Chunk struct {
	Key         bool
	Timestamp   int64 // microseconds
	Duration    int64 // microseconds, when HasDuration
	HasDuration bool
	Data        []byte
}

func (c Chunk) sample() media.Sample {
	pts := time.Duration(c.Timestamp) * time.Microsecond
	s := media.Sample{PTS: pts, DTS: pts, Key: c.Key, Data: c.Data}
	if c.HasDuration {
		s.Duration = time.Duration(c.Duration) * time.Microsecond
	}
	return s
}

// durations remembers chunk durations by timestamp so decoder output
// (which carries the sample's PTS) gets the chunk's duration back. Bounded
// FIFO: decoders reorder within a few frames.
type durations struct {
	ts  [64]int64
	dur [64]int64
	has [64]bool
	n   int
}

func (d *durations) put(ts, dur int64, has bool) {
	i := d.n % len(d.ts)
	d.ts[i], d.dur[i], d.has[i] = ts, dur, has
	d.n++
}

func (d *durations) get(ts int64) (int64, bool) {
	for k := 0; k < len(d.ts) && k < d.n; k++ {
		i := (d.n - 1 - k) % len(d.ts)
		if d.ts[i] == ts {
			return d.dur[i], d.has[i]
		}
	}
	return 0, false
}

// VideoDecoderConfig is a validated VideoDecoderConfig.
type VideoDecoderConfig struct {
	Codec                   VideoCodec
	Description             []byte
	CodedWidth, CodedHeight int
	Accel                   Accel
	OptimizeForLatency      bool
	// NoPlatform: hardware and OS decoders are not allowed for the site
	// (video.Options.NoPlatform; engine/hwvpolicy.go).
	NoPlatform bool
}

// DecodedFrame is one output of a VideoDecoder.
type DecodedFrame struct {
	Frame       *Frame
	Timestamp   int64
	Duration    int64
	HasDuration bool
}

// VideoDecoder drives one video.Decoder for a WebCodecs VideoDecoder. It
// is used from one goroutine at a time (the codec's Worker).
type VideoDecoder struct {
	dec   video.Decoder
	cfg   VideoDecoderConfig
	durs  durations
	avcc  int // H.264 NAL length size (0: Annex B)
	impl  string
	limit int // frames decoded since configure (for tests)
}

// Errors of the decoders, mapped to DOMExceptions by the bindings.
var (
	// ErrConfig: the codec cannot be configured (NotSupportedError).
	ErrConfig = errors.New("webcodecs: unsupported configuration")
	// ErrDecode: undecodable data (EncodingError).
	ErrDecode = errors.New("webcodecs: decoding error")
)

// Configure creates the decoder. Errors wrap ErrConfig.
func (d *VideoDecoder) Configure(c VideoDecoderConfig) error {
	if d.dec != nil {
		d.dec.Close()
		d.dec = nil
	}
	d.cfg = c
	d.avcc = 0
	if !VideoDecoderSupportedFor(c.Codec, c.CodedWidth, c.CodedHeight, c.Accel, c.NoPlatform) {
		return fmt.Errorf("%w: %s", ErrConfig, c.Codec.String)
	}
	opts := video.Options{LowLatency: c.OptimizeForLatency, NoPlatform: c.NoPlatform}
	var dec video.Decoder
	switch c.Codec.Codec {
	case media.CodecH264, media.CodecHEVC:
		var err error
		if dec, err = hw.NewDecoder(c.Codec.Codec, hw.DecoderOptions{Options: opts, LowLatency: c.OptimizeForLatency}); err != nil {
			return fmt.Errorf("%w: %v", ErrConfig, err)
		}
		if c.Codec.Codec == media.CodecH264 && len(c.Description) > 0 {
			if d.avcc = AVCLengthSize(c.Description); d.avcc == 0 {
				dec.Close()
				return fmt.Errorf("%w: invalid avcC description", ErrConfig)
			}
		}
	default:
		dec = video.NewWithOptions(c.Codec.Codec, opts)
	}
	if dec == nil {
		return fmt.Errorf("%w: no decoder for %s", ErrConfig, c.Codec.String)
	}
	if err := dec.Configure(c.Description, c.CodedWidth, c.CodedHeight); err != nil {
		dec.Close()
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	d.dec = dec
	if r, ok := dec.(video.ImplementationReporter); ok {
		d.impl, _ = r.Implementation()
	}
	return nil
}

// AVCLength returns the configured H.264 NAL length size (0: Annex B).
func (d *VideoDecoder) AVCLength() int { return d.avcc }

// Decode decodes one chunk. Errors wrap ErrDecode; the decoder must then
// be closed (WebCodecs closes the codec with an EncodingError).
func (d *VideoDecoder) Decode(c Chunk) (out []DecodedFrame, err error) {
	if d.dec == nil {
		return nil, fmt.Errorf("%w: not configured", ErrDecode)
	}
	if len(c.Data) > media.MaxSampleSize {
		return nil, fmt.Errorf("%w: chunk too large", ErrDecode)
	}
	d.durs.put(c.Timestamp, c.Duration, c.HasDuration)
	frames, derr := safeDecode(d.dec, c.sample())
	out = d.wrap(frames)
	if derr != nil {
		return out, fmt.Errorf("%w: %v", ErrDecode, derr)
	}
	return out, nil
}

// safeDecode is Decode with a recover (decoders recover themselves; this
// is the last line).
func safeDecode(dec video.Decoder, s media.Sample) (fr []*video.Frame, err error) {
	defer func() {
		if r := recover(); r != nil {
			fr, err = nil, fmt.Errorf("decoder panic: %v", r)
		}
	}()
	return dec.Decode(s)
}

func (d *VideoDecoder) wrap(frames []*video.Frame) []DecodedFrame {
	var out []DecodedFrame
	for _, v := range frames {
		if v == nil {
			continue
		}
		ts := int64(v.PTS / time.Microsecond)
		dur, has := d.durs.get(ts)
		fr := FrameFromDecoded(v)
		if fr == nil {
			continue
		}
		out = append(out, DecodedFrame{Frame: fr, Timestamp: ts, Duration: dur, HasDuration: has})
	}
	return out
}

// Flush returns the frames still held for reordering and resets the
// decoder for a new key frame.
func (d *VideoDecoder) Flush() []DecodedFrame {
	if d.dec == nil {
		return nil
	}
	var frames []*video.Frame
	func() {
		defer func() { recover() }()
		frames = d.dec.Flush()
	}()
	return d.wrap(frames)
}

// Reset drops decoder state and held frames.
func (d *VideoDecoder) Reset() {
	for _, f := range d.Flush() {
		f.Frame.Unref()
	}
}

// Close releases the decoder.
func (d *VideoDecoder) Close() {
	if d.dec != nil {
		func() {
			defer func() { recover() }()
			d.dec.Close()
		}()
		d.dec = nil
	}
}

// Implementation names the decoder in use (diagnostics).
func (d *VideoDecoder) Implementation() string {
	if r, ok := d.dec.(video.ImplementationReporter); ok && d.dec != nil {
		if n, _ := r.Implementation(); n != "" {
			return n
		}
	}
	return d.impl
}
