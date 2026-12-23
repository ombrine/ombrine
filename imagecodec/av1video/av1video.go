// Package av1video exposes the AV1 video decoder of imagecodec (the AVIF
// AV1 decoder extended with inter frames, reference frames and film grain)
// to packages outside imagecodec, chiefly media/codec/video/av1.
//
// Input is AV1 in the low-overhead OBU format (Section 5 of the AV1
// specification), one temporal unit per Decode call, as carried in MP4 and
// WebM samples. The decoder parses untrusted input: sizes are checked
// against Options limits before allocation and no panic escapes Decode.
package av1video

import (
	"errors"
	"fmt"

	"browser/imagecodec/internal/avif/av1"
	"browser/imagecodec/internal/common"
)

// Errors returned (wrapped) by the decoder; test with errors.Is.
var (
	ErrFormat      = common.ErrFormat
	ErrUnsupported = common.ErrUnsupported
	ErrLimit       = common.ErrLimit
	ErrTruncated   = common.ErrTruncated
	// ErrNeedKeyFrame: an inter frame arrived before any key frame (after
	// New or Reset); the temporal unit is dropped.
	ErrNeedKeyFrame = av1.ErrNeedKeyFrame
)

// Options configures a Decoder. Zero fields mean defaults.
type Options struct {
	// MaxWidth, MaxHeight, MaxPixels bound the decoded frame size.
	MaxWidth, MaxHeight, MaxPixels int
	// Threads bounds the goroutines a frame decode uses (tiles, post
	// filter rows). 0 or 1 decodes on the calling goroutine.
	Threads int
	// NoFilmGrain skips film grain synthesis.
	NoFilmGrain bool
}

// Frame is a decoded picture: planar samples, one uint16 per sample for
// every bit depth. Frames are immutable; call Release when done so the
// decoder can recycle the buffer (unreleased frames are garbage collected).
type Frame struct {
	// Width and Height are the decoded size (UpscaledWidth x FrameHeight).
	Width, Height int
	// RenderWidth and RenderHeight are the frame header's render_size.
	RenderWidth, RenderHeight int
	BitDepth                  int  // 8, 10 or 12
	Mono                      bool // 4:0:0: only Planes[0] is valid
	// SubX and SubY are the chroma subsampling shifts.
	SubX, SubY int
	// Planes holds Y, U, V; sample (x, y) of plane p is
	// Planes[p][y*Stride[p]+x].
	Planes [3][]uint16
	Stride [3]int

	// Colour configuration from the sequence header (ISO/IEC 23091-4 codes).
	ColorPrimaries          int
	TransferCharacteristics int
	MatrixCoefficients      int
	FullRange               bool
	ChromaSamplePosition    int

	f *av1.Frame
}

// PlaneWidth returns the width of plane p in samples.
func (f *Frame) PlaneWidth(p int) int {
	if p == 0 {
		return f.Width
	}
	return (f.Width + f.SubX) >> f.SubX
}

// PlaneHeight returns the height of plane p in samples.
func (f *Frame) PlaneHeight(p int) int {
	if p == 0 {
		return f.Height
	}
	return (f.Height + f.SubY) >> f.SubY
}

// Release lets the decoder reuse the frame's buffer. The planes must not be
// read afterwards. Calling it more than once is harmless.
func (f *Frame) Release() {
	if f == nil || f.f == nil {
		return
	}
	fr := f.f
	f.f = nil
	fr.Release()
}

// SequenceInfo is the essentials of the active sequence header.
type SequenceInfo struct {
	Profile                 int
	StillPicture            bool
	MaxFrameWidth           int
	MaxFrameHeight          int
	BitDepth                int
	Mono                    bool
	SubX, SubY              int
	ColorPrimaries          int
	TransferCharacteristics int
	MatrixCoefficients      int
	FullRange               bool
}

// Decoder decodes one AV1 video stream. It is not safe for concurrent use.
type Decoder struct {
	v *av1.VideoDecoder
}

// New returns a decoder.
func New(o Options) *Decoder {
	l := common.Limits{MaxWidth: o.MaxWidth, MaxHeight: o.MaxHeight, MaxPixels: int64(o.MaxPixels)}
	return &Decoder{v: av1.NewVideoDecoder(av1.VideoOptions{
		Options: av1.Options{Limits: l, NoFilmGrain: o.NoFilmGrain},
		Threads: o.Threads,
	})}
}

// guard turns an escaped panic into an ErrFormat error (defence in depth;
// the decoder does not panic on hostile input by design).
func (d *Decoder) guard(err *error) {
	if r := recover(); r != nil {
		d.v.Reset()
		*err = fmt.Errorf("%w: av1video: internal error: %v", ErrFormat, r)
	}
}

// SetConfigOBUs parses OBUs (the av1C configOBUs, or any OBU stream) and
// makes the first sequence header found active.
func (d *Decoder) SetConfigOBUs(obus []byte) (err error) {
	defer d.guard(&err)
	return d.v.SetSequenceHeader(obus)
}

// Decode decodes one temporal unit and returns the frames it shows, in
// output order. On error the frames decoded before the error are still
// returned; the decoder stays usable.
func (d *Decoder) Decode(tu []byte) (out []*Frame, err error) {
	defer d.guard(&err)
	frs, err := d.v.Decode(tu)
	for _, f := range frs {
		out = append(out, wrap(f))
	}
	return out, err
}

func wrap(f *av1.Frame) *Frame {
	return &Frame{
		Width:                   f.Width,
		Height:                  f.Height,
		RenderWidth:             f.RenderWidth,
		RenderHeight:            f.RenderHeight,
		BitDepth:                f.BitDepth,
		Mono:                    f.Mono,
		SubX:                    f.SubX,
		SubY:                    f.SubY,
		Planes:                  f.Planes,
		Stride:                  f.Stride,
		ColorPrimaries:          f.ColorPrimaries,
		TransferCharacteristics: f.TransferCharacteristics,
		MatrixCoefficients:      f.MatrixCoefficients,
		FullRange:               f.FullRange,
		ChromaSamplePosition:    f.ChromaSamplePosition,
		f:                       f,
	}
}

// Reset drops all reference state (before a seek); the next temporal unit
// must start with a key frame. The sequence header is kept.
func (d *Decoder) Reset() { d.v.Reset() }

// Close releases the reference frames.
func (d *Decoder) Close() { d.v.Close() }

// SequenceInfo returns the active sequence header's essentials, or nil
// before one was seen.
func (d *Decoder) SequenceInfo() *SequenceInfo {
	si := d.v.SequenceInfo()
	if si == nil {
		return nil
	}
	return &SequenceInfo{
		Profile:                 si.Profile,
		StillPicture:            si.StillPicture,
		MaxFrameWidth:           si.MaxFrameWidth,
		MaxFrameHeight:          si.MaxFrameHeight,
		BitDepth:                si.BitDepth,
		Mono:                    si.Mono,
		SubX:                    si.SubX,
		SubY:                    si.SubY,
		ColorPrimaries:          si.ColorPrimaries,
		TransferCharacteristics: si.TransferCharacteristics,
		MatrixCoefficients:      si.MatrixCoefficients,
		FullRange:               si.FullRange,
	}
}

// ConfigRecord is a parsed AV1CodecConfigurationRecord (av1C box payload,
// also the WebM CodecPrivate of V_AV1).
type ConfigRecord struct {
	Profile, Level, Tier     int
	BitDepth                 int
	Mono                     bool
	SubX, SubY               int
	ChromaSamplePosition     int
	InitialPresentationDelay int // -1 when absent
	// ConfigOBUs are the configOBUs (usually a sequence header); they
	// alias the input.
	ConfigOBUs []byte
}

var errConfig = errors.New("av1video: invalid av1C record")

// ParseConfigRecord parses an AV1CodecConfigurationRecord (AV1-ISOBMFF
// 2.3.3): marker (1) version (7) = 0x81, seq_profile (3)
// seq_level_idx_0 (5), seq_tier_0 high_bitdepth twelve_bit monochrome
// chroma_subsampling_x chroma_subsampling_y chroma_sample_position (2),
// reserved (3) initial_presentation_delay_present (1)
// initial_presentation_delay_minus_one / reserved (4), configOBUs.
func ParseConfigRecord(b []byte) (*ConfigRecord, error) {
	if len(b) < 4 {
		return nil, fmt.Errorf("%w: %w: too short", ErrFormat, errConfig)
	}
	if b[0]&0x80 == 0 || b[0]&0x7f != 1 {
		return nil, fmt.Errorf("%w: %w: marker/version 0x%02x", ErrFormat, errConfig, b[0])
	}
	c := &ConfigRecord{
		Profile:                  int(b[1] >> 5),
		Level:                    int(b[1] & 31),
		Tier:                     int(b[2] >> 7),
		InitialPresentationDelay: -1,
		ConfigOBUs:               b[4:],
	}
	high := b[2]&0x40 != 0
	twelve := b[2]&0x20 != 0
	c.Mono = b[2]&0x10 != 0
	c.SubX = int(b[2]>>3) & 1
	c.SubY = int(b[2]>>2) & 1
	c.ChromaSamplePosition = int(b[2] & 3)
	switch {
	case c.Profile == 2 && high && twelve:
		c.BitDepth = 12
	case high:
		c.BitDepth = 10
	default:
		c.BitDepth = 8
	}
	if b[3]&0x10 != 0 {
		c.InitialPresentationDelay = int(b[3]&15) + 1
	}
	return c, nil
}
