// Package pcm decodes uncompressed and G.711 companded audio (WAV, MP4
// ipcm/lpcm/sowt/twos/fl32/fl64/alaw/ulaw, Matroska A_PCM/*) into the
// interleaved float32 buffers of media/codec/audio.
//
// media.Track.Config for media.CodecPCM is the small binary Format record
// produced by Format.Encode (see Format for the layout). Containers that
// carry PCM build it from their own sample description; ParseConfig reads
// it back.
package pcm

import (
	"encoding/binary"
	"errors"
	"math"
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.Register(media.CodecPCM, func() audio.Decoder { return NewDecoder() })
}

// Encoding is the sample encoding of a PCM stream.
type Encoding uint8

// Sample encodings. "LE"/"BE" is the byte order; 8-bit and G.711 have
// none.
const (
	EncodingInvalid Encoding = iota
	U8                       // unsigned 8-bit, 128 = silence (WAV, Matroska A_PCM/INT/LIT 8-bit)
	S8                       // signed 8-bit (MP4 twos/sowt 8-bit)
	S16LE
	S16BE
	S24LE
	S24BE
	S32LE
	S32BE
	F32LE
	F32BE
	F64LE
	F64BE
	ALaw  // ITU-T G.711 A-law
	MuLaw // ITU-T G.711 mu-law
	encodingCount
)

var encodingNames = [...]string{"invalid", "u8", "s8", "s16le", "s16be", "s24le", "s24be",
	"s32le", "s32be", "f32le", "f32be", "f64le", "f64be", "alaw", "mulaw"}

func (e Encoding) String() string {
	if int(e) < len(encodingNames) {
		return encodingNames[e]
	}
	return "invalid"
}

// BytesPerSample returns the size of one sample of one channel (0 for an
// invalid encoding).
func (e Encoding) BytesPerSample() int {
	switch e {
	case U8, S8, ALaw, MuLaw:
		return 1
	case S16LE, S16BE:
		return 2
	case S24LE, S24BE:
		return 3
	case S32LE, S32BE, F32LE, F32BE:
		return 4
	case F64LE, F64BE:
		return 8
	}
	return 0
}

// IntEncoding returns the integer encoding for a sample size in bits
// (8, 16, 24, 32), signedness (8-bit only) and byte order; EncodingInvalid
// otherwise.
func IntEncoding(bits int, signed8, bigEndian bool) Encoding {
	switch bits {
	case 8:
		if signed8 {
			return S8
		}
		return U8
	case 16:
		if bigEndian {
			return S16BE
		}
		return S16LE
	case 24:
		if bigEndian {
			return S24BE
		}
		return S24LE
	case 32:
		if bigEndian {
			return S32BE
		}
		return S32LE
	}
	return EncodingInvalid
}

// FloatEncoding returns the IEEE float encoding for 32 or 64 bits.
func FloatEncoding(bits int, bigEndian bool) Encoding {
	switch bits {
	case 32:
		if bigEndian {
			return F32BE
		}
		return F32LE
	case 64:
		if bigEndian {
			return F64BE
		}
		return F64LE
	}
	return EncodingInvalid
}

// Format describes a PCM stream. It is what media.Track.Config carries for
// media.CodecPCM.
//
// Encoded layout (ConfigSize = 12 bytes, all fields fixed):
//
//	0..3   magic "PCM\x01" (version 1)
//	4      Encoding
//	5      channel count (1..media.MaxChannels; 0 = take it from Configure)
//	6..7   reserved, zero
//	8..11  channel layout, little-endian uint32 (audio.Layout bits, WAVE
//	       dwChannelMask semantics; 0 = audio.DefaultLayout(channels))
//
// The sample rate is not part of the record: it is media.Track.SampleRate
// (the decoder's Configure argument).
type Format struct {
	Encoding Encoding
	Channels int
	Layout   audio.Layout
}

// ConfigSize is the length of an encoded Format.
const ConfigSize = 12

var configMagic = [4]byte{'P', 'C', 'M', 1}

// Encode returns the Track.Config form of f.
func (f Format) Encode() []byte {
	b := make([]byte, ConfigSize)
	copy(b, configMagic[:])
	b[4] = byte(f.Encoding)
	if f.Channels > 0 && f.Channels <= 255 {
		b[5] = byte(f.Channels)
	}
	binary.LittleEndian.PutUint32(b[8:], uint32(f.Layout))
	return b
}

// ErrBadConfig is returned by ParseConfig for malformed records.
var ErrBadConfig = errors.New("pcm: invalid config record")

// ParseConfig decodes a record written by Format.Encode.
func ParseConfig(b []byte) (Format, error) {
	if len(b) < ConfigSize || [4]byte(b[:4]) != configMagic {
		return Format{}, ErrBadConfig
	}
	f := Format{
		Encoding: Encoding(b[4]),
		Channels: int(b[5]),
		Layout:   audio.Layout(binary.LittleEndian.Uint32(b[8:])),
	}
	if f.Encoding == EncodingInvalid || f.Encoding >= encodingCount || f.Channels > media.MaxChannels {
		return Format{}, ErrBadConfig
	}
	return f, nil
}

// Decoder converts PCM samples to float32. The Data of a returned Buffer
// stays valid until the next Decode call.
type Decoder struct {
	f          Format
	rate       int
	configured bool
	buf        audio.Buffer
	data       []float32

	delay   int // CodecDelay frames still to trim at the start
	delayNS time.Duration
}

// NewDecoder returns an unconfigured decoder.
func NewDecoder() *Decoder { return &Decoder{} }

// Configure sets the format. cfg is a Format record; an empty cfg means
// signed 16-bit little-endian (the most common headerless PCM).
// channels overrides the record's channel count when the record says 0.
func (d *Decoder) Configure(cfg []byte, sampleRate, channels int) error {
	d.configured = false
	var f Format
	if len(cfg) == 0 {
		f = Format{Encoding: S16LE}
	} else {
		var err error
		if f, err = ParseConfig(cfg); err != nil {
			return audio.Unsupportedf("pcm: %v", err)
		}
	}
	if f.Channels == 0 {
		f.Channels = channels
	}
	if f.Channels <= 0 || f.Channels > media.MaxChannels {
		return audio.Unsupportedf("pcm: %d channels", f.Channels)
	}
	if sampleRate <= 0 || sampleRate > media.MaxSampleRate {
		return audio.Unsupportedf("pcm: sample rate %d", sampleRate)
	}
	if f.Layout != 0 && f.Layout.Count() != f.Channels {
		f.Layout = 0
	}
	d.f, d.rate, d.configured = f, sampleRate, true
	d.resetDelay()
	return nil
}

// SetCodecDelay sets the amount of decoded audio to drop at the start of
// the stream and after each Flush (media.Track.CodecDelay).
func (d *Decoder) SetCodecDelay(t time.Duration) {
	if t < 0 {
		t = 0
	}
	d.delayNS = t
	d.resetDelay()
}

func (d *Decoder) resetDelay() {
	d.delay = 0
	if d.rate > 0 && d.delayNS > 0 {
		d.delay = audio.DurationFrames(d.delayNS, d.rate)
	}
}

// Format returns the configured format.
func (d *Decoder) Format() Format { return d.f }

// Decode converts one sample. Trailing bytes that do not form a whole
// frame are ignored; a sample shorter than one frame is corrupt.
func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, func() { b = nil })
	if !d.configured {
		return nil, audio.ErrNotConfigured
	}
	if len(s.Data) > media.MaxSampleSize {
		return nil, audio.Corruptf("pcm: sample of %d bytes", len(s.Data))
	}
	ch := d.f.Channels
	bps := d.f.Encoding.BytesPerSample()
	frames := len(s.Data) / (bps * ch)
	if frames == 0 {
		if len(s.Data) == 0 {
			return nil, nil
		}
		return nil, audio.Corruptf("pcm: partial frame (%d bytes)", len(s.Data))
	}
	n := frames * ch
	if cap(d.data) < n {
		d.data = make([]float32, n)
	}
	out := d.data[:n]
	Convert(out, s.Data[:n*bps], d.f.Encoding)

	pts := s.PTS
	if d.delay > 0 {
		skip := min(d.delay, frames)
		d.delay -= skip
		out = out[skip*ch:]
		frames -= skip
		pts += framesToDur(skip, d.rate)
	}
	if s.DiscardPadding > 0 && frames > 0 {
		drop := audio.DurationFrames(s.DiscardPadding, d.rate)
		drop = min(drop, frames)
		frames -= drop
		out = out[:frames*ch]
	}
	if frames == 0 {
		return nil, nil
	}
	d.buf = audio.Buffer{PTS: pts, SampleRate: d.rate, Channels: ch, Layout: d.f.Layout, Data: out}
	if d.buf.Layout == 0 {
		d.buf.Layout = audio.DefaultLayout(ch)
	}
	return &d.buf, nil
}

func framesToDur(n, rate int) time.Duration {
	return time.Duration(int64(n) * int64(time.Second) / int64(rate))
}

// Flush resets the start-of-stream trimming state.
func (d *Decoder) Flush() { d.resetDelay() }

// Close releases the buffers.
func (d *Decoder) Close() { d.data = nil; d.buf = audio.Buffer{} }

const (
	scale8  = 1.0 / 128
	scale16 = 1.0 / 32768
	scale24 = 1.0 / 8388608
	scale32 = 1.0 / 2147483648
)

// Convert decodes len(dst) samples of encoding e from src (which must hold
// at least len(dst)*e.BytesPerSample() bytes) into dst. Non-finite float
// input becomes 0.
func Convert(dst []float32, src []byte, e Encoding) {
	switch e {
	case U8:
		src = src[:len(dst)]
		for i, v := range src {
			dst[i] = float32(int(v)-128) * scale8
		}
	case S8:
		src = src[:len(dst)]
		for i, v := range src {
			dst[i] = float32(int8(v)) * scale8
		}
	case S16LE:
		src = src[:2*len(dst)]
		for i := range dst {
			dst[i] = float32(int16(binary.LittleEndian.Uint16(src[2*i:]))) * scale16
		}
	case S16BE:
		src = src[:2*len(dst)]
		for i := range dst {
			dst[i] = float32(int16(binary.BigEndian.Uint16(src[2*i:]))) * scale16
		}
	case S24LE:
		src = src[:3*len(dst)]
		for i := range dst {
			p := src[3*i : 3*i+3]
			v := int32(uint32(p[0])<<8|uint32(p[1])<<16|uint32(p[2])<<24) >> 8
			dst[i] = float32(v) * scale24
		}
	case S24BE:
		src = src[:3*len(dst)]
		for i := range dst {
			p := src[3*i : 3*i+3]
			v := int32(uint32(p[2])<<8|uint32(p[1])<<16|uint32(p[0])<<24) >> 8
			dst[i] = float32(v) * scale24
		}
	case S32LE:
		src = src[:4*len(dst)]
		for i := range dst {
			dst[i] = float32(float64(int32(binary.LittleEndian.Uint32(src[4*i:]))) * scale32)
		}
	case S32BE:
		src = src[:4*len(dst)]
		for i := range dst {
			dst[i] = float32(float64(int32(binary.BigEndian.Uint32(src[4*i:]))) * scale32)
		}
	case F32LE:
		src = src[:4*len(dst)]
		for i := range dst {
			dst[i] = finite32(math.Float32frombits(binary.LittleEndian.Uint32(src[4*i:])))
		}
	case F32BE:
		src = src[:4*len(dst)]
		for i := range dst {
			dst[i] = finite32(math.Float32frombits(binary.BigEndian.Uint32(src[4*i:])))
		}
	case F64LE:
		src = src[:8*len(dst)]
		for i := range dst {
			dst[i] = finite64(math.Float64frombits(binary.LittleEndian.Uint64(src[8*i:])))
		}
	case F64BE:
		src = src[:8*len(dst)]
		for i := range dst {
			dst[i] = finite64(math.Float64frombits(binary.BigEndian.Uint64(src[8*i:])))
		}
	case ALaw:
		src = src[:len(dst)]
		for i, v := range src {
			dst[i] = float32(alawTable[v]) * scale16
		}
	case MuLaw:
		src = src[:len(dst)]
		for i, v := range src {
			dst[i] = float32(mulawTable[v]) * scale16
		}
	default:
		clear(dst)
	}
}

// finite32 maps NaN and ±Inf to 0 and clamps absurd magnitudes to ±1e30,
// as finite64 does (hostile float PCM must not poison the mixer or the
// resampler: filter overshoot on ±MaxFloat32 overflows to ±Inf).
func finite32(v float32) float32 {
	if v-v != 0 { // NaN or Inf
		return 0
	}
	return min(max(v, -1e30), 1e30)
}

func finite64(v float64) float32 {
	if v-v != 0 {
		return 0
	}
	// Clamp absurd magnitudes so the float32 conversion stays finite.
	if v > 1e30 {
		return 1e30
	}
	if v < -1e30 {
		return -1e30
	}
	return float32(v)
}

var alawTable, mulawTable [256]int16

func init() {
	for i := range 256 {
		alawTable[i] = alawToLinear(byte(i))
		mulawTable[i] = mulawToLinear(byte(i))
	}
}

// alawToLinear is the G.711 A-law expansion (16-bit linear output).
func alawToLinear(a byte) int16 {
	a ^= 0x55
	t := int(a&0x0f) << 4
	seg := int(a&0x70) >> 4
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= seg - 1
	}
	if a&0x80 != 0 {
		return int16(t)
	}
	return int16(-t)
}

// mulawToLinear is the G.711 mu-law expansion (16-bit linear output).
func mulawToLinear(u byte) int16 {
	u = ^u
	t := (int(u&0x0f) << 3) + 0x84
	t <<= (u & 0x70) >> 4
	if u&0x80 != 0 {
		return int16(0x84 - t)
	}
	return int16(t - 0x84)
}
