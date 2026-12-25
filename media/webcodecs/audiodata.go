package webcodecs

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Audio limits for AudioData built by script.
const (
	MaxAudioChannels = 256
	// MaxAudioBytes bounds one AudioData's sample bytes.
	MaxAudioBytes = 256 << 20
)

// Audio is the media resource of an AudioData: samples in Format, planar
// data channel after channel. Immutable, shared by clones.
type Audio struct {
	Format     SampleFormat
	SampleRate float64
	Frames     int
	Channels   int
	Data       []byte
}

// Bytes is the memory held.
func (a *Audio) Bytes() int64 { return int64(len(a.Data)) }

// NewAudio validates an AudioDataInit and copies data.
func NewAudio(f SampleFormat, rate float64, frames, channels int, data []byte) (*Audio, error) {
	if f == SampleNone || f >= sampleFormatCount {
		return nil, typeErrf("Invalid format.")
	}
	if !(rate > 0) || math.IsInf(rate, 0) {
		return nil, typeErrf("Invalid sampleRate.")
	}
	if frames <= 0 {
		return nil, typeErrf("Invalid numberOfFrames.")
	}
	if channels <= 0 || channels > MaxAudioChannels {
		return nil, typeErrf("Invalid numberOfChannels.")
	}
	n := int64(frames) * int64(channels) * int64(f.Bytes())
	if n > MaxAudioBytes {
		return nil, typeErrf("AudioData is too large.")
	}
	if int64(len(data)) < n {
		return nil, typeErrf("data is too small: needs %d bytes, has %d.", n, len(data))
	}
	return &Audio{Format: f, SampleRate: rate, Frames: frames, Channels: channels, Data: append([]byte(nil), data[:n]...)}, nil
}

// AudioFromFloat builds an f32-planar resource from interleaved float32
// PCM (decoder output).
func AudioFromFloat(pcm []float32, channels int, rate int) *Audio {
	if channels <= 0 || len(pcm) < channels {
		return nil
	}
	frames := len(pcm) / channels
	a := &Audio{Format: F32Planar, SampleRate: float64(rate), Frames: frames, Channels: channels, Data: make([]byte, 4*frames*channels)}
	for c := 0; c < channels; c++ {
		d := a.Data[4*c*frames:]
		for i := 0; i < frames; i++ {
			binary.LittleEndian.PutUint32(d[4*i:], math.Float32bits(pcm[i*channels+c]))
		}
	}
	return a
}

// DurationMicros is the duration in microseconds (floor).
func (a *Audio) DurationMicros() int64 {
	if a.SampleRate <= 0 {
		return 0
	}
	return int64(float64(a.Frames) * 1e6 / a.SampleRate)
}

// AudioCopyOptions are the parsed AudioDataCopyToOptions.
type AudioCopyOptions struct {
	Plane       int
	FrameOffset int
	FrameCount  int // -1: to the end
	Format      SampleFormat
}

// errRange returns an error wrapping ErrRange.
func errRange(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRange, fmt.Sprintf(format, args...))
}

// CopySize is "compute copy element count" times the sample size.
func (a *Audio) CopySize(o AudioCopyOptions) (int, error) {
	dst := o.Format
	if dst == SampleNone {
		dst = a.Format
	}
	if o.Plane < 0 {
		return 0, errRange("plane index %d is out of range.", o.Plane)
	}
	if dst.Planar() {
		if o.Plane >= a.Channels {
			return 0, errRange("plane index %d is out of range.", o.Plane)
		}
	} else if o.Plane > 0 {
		return 0, errRange("plane index %d is out of range for an interleaved format.", o.Plane)
	}
	if o.FrameOffset < 0 || o.FrameOffset >= a.Frames {
		return 0, errRange("frameOffset %d is out of range.", o.FrameOffset)
	}
	count := a.Frames - o.FrameOffset
	if o.FrameCount >= 0 {
		if o.FrameCount > count {
			return 0, errRange("frameCount %d is out of range.", o.FrameCount)
		}
		count = o.FrameCount
	}
	n := count
	if !dst.Planar() {
		n *= a.Channels
	}
	return n * dst.Bytes(), nil
}

// CopyTo writes the selected samples, converted, into dst (CopySize
// bytes, checked by the caller).
func (a *Audio) CopyTo(dst []byte, o AudioCopyOptions) error {
	size, err := a.CopySize(o)
	if err != nil {
		return err
	}
	if len(dst) < size {
		return typeErrf("destination is too small.")
	}
	df := o.Format
	if df == SampleNone {
		df = a.Format
	}
	count := a.Frames - o.FrameOffset
	if o.FrameCount >= 0 {
		count = o.FrameCount
	}
	sb, db := a.Format.Bytes(), df.Bytes()
	src := a.Format.interleaved()
	dfi := df.interleaved()
	// sample (frame, channel) offset in the source
	at := func(fr, ch int) int {
		if a.Format.Planar() {
			return (ch*a.Frames + fr) * sb
		}
		return (fr*a.Channels + ch) * sb
	}
	if df.Planar() {
		for i := 0; i < count; i++ {
			convertSample(dst[i*db:], dfi, a.Data[at(o.FrameOffset+i, o.Plane):], src)
		}
		return nil
	}
	k := 0
	for i := 0; i < count; i++ {
		for ch := 0; ch < a.Channels; ch++ {
			convertSample(dst[k*db:], dfi, a.Data[at(o.FrameOffset+i, ch):], src)
			k++
		}
	}
	return nil
}

// convertSample converts one sample between interleaved formats, always
// through a float32 with Chromium's asymmetric scaling (as Chromium does,
// also between two integer formats).
func convertSample(d []byte, df SampleFormat, s []byte, sf SampleFormat) {
	if df == sf {
		copy(d[:df.Bytes()], s)
		return
	}
	// integers to float: asymmetric, so both ends map to -1 and +1
	// (Chromium's FixedSampleTypeTraits)
	asym := func(v, neg, pos float64) float64 {
		if v < 0 {
			return v / neg
		}
		return v / pos
	}
	var f float64
	switch sf {
	case U8:
		f = asym(float64(int(s[0])-128), 128, 127)
	case S16:
		f = asym(float64(int16(binary.LittleEndian.Uint16(s))), 32768, 32767)
	case S32:
		f = asym(float64(int32(binary.LittleEndian.Uint32(s))), 2147483648, 2147483647)
	case F32:
		f = float64(math.Float32frombits(binary.LittleEndian.Uint32(s)))
	}
	f = float64(float32(f))
	if df == F32 {
		binary.LittleEndian.PutUint32(d, math.Float32bits(float32(f)))
		return
	}
	if math.IsNaN(f) {
		f = 0
	}
	f = max(-1, min(1, f))
	// float32 arithmetic, as Chromium (float32(2^31-1) is 2^31, so +1.0
	// is clamped below)
	scale := func(neg, pos float64) float64 {
		k := float32(pos)
		if f < 0 {
			k = float32(neg)
		}
		return min(float64(float32(f)*k), pos)
	}
	switch df {
	case U8:
		d[0] = byte(int(scale(128, 127)) + 128)
	case S16:
		binary.LittleEndian.PutUint16(d, uint16(int16(scale(32768, 32767))))
	case S32:
		binary.LittleEndian.PutUint32(d, uint32(int32(scale(2147483648, 2147483647))))
	}
}

// Float32 returns the samples as interleaved float32 (encoder input).
func (a *Audio) Float32() []float32 {
	out := make([]float32, a.Frames*a.Channels)
	b := make([]byte, 4)
	src := a.Format.interleaved()
	sb := a.Format.Bytes()
	for fr := 0; fr < a.Frames; fr++ {
		for ch := 0; ch < a.Channels; ch++ {
			off := (fr*a.Channels + ch) * sb
			if a.Format.Planar() {
				off = (ch*a.Frames + fr) * sb
			}
			convertSample(b, F32, a.Data[off:], src)
			out[fr*a.Channels+ch] = math.Float32frombits(binary.LittleEndian.Uint32(b))
		}
	}
	return out
}
