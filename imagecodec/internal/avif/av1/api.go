// Package av1 decodes AV1 still pictures (key frames / intra-only frames)
// as carried in AVIF image items. It follows the decoding process of the
// AV1 Bitstream & Decoding Process Specification (AOMedia); variable and
// table names mirror the specification so the code can be checked against
// it. Only the intra coding tools are implemented: inter frames are
// rejected with ErrUnsupported.
//
// The decoder parses untrusted input: every size is checked against
// Options limits before allocation, all loops are bounded by the frame
// size, and reading past the end of the data yields zeros (as the spec's
// padding does) rather than an error or a panic.
package av1

import (
	"browser/imagecodec/internal/common"
)

// Options configures a decode.
type Options struct {
	// Limits bounds the decoded frame size (MaxWidth, MaxHeight,
	// MaxPixels are used). Zero fields mean the imagecodec defaults.
	Limits common.Limits
	// NoFilmGrain skips film grain synthesis even when the bitstream
	// signals apply_grain.
	NoFilmGrain bool
	// Stop, if set, is polled once per superblock row and between the
	// post-filter stages; when it returns true Decode fails with
	// common.ErrStopped.
	Stop func() bool
}

// Frame is a decoded picture: planar samples (one uint16 per sample for
// every bit depth), after all in-loop filters, superres upscaling and (unless
// disabled) film grain synthesis.
type Frame struct {
	// Width and Height are the decoded (upscaled) frame size in luma
	// samples: UpscaledWidth x FrameHeight.
	Width, Height int
	// RenderWidth and RenderHeight are the render_size from the frame
	// header (informative; AVIF uses ispe/clap instead).
	RenderWidth, RenderHeight int
	BitDepth                  int  // 8, 10 or 12
	Mono                      bool // 4:0:0: only Planes[0] is valid
	// SubX and SubY are the chroma subsampling shifts (1,1 = 4:2:0;
	// 1,0 = 4:2:2; 0,0 = 4:4:4).
	SubX, SubY int
	// Planes holds Y, U, V. Plane p has size PlaneWidth(p) x PlaneHeight(p);
	// sample (x, y) is Planes[p][y*Stride[p]+x].
	Planes [3][]uint16
	Stride [3]int

	// Color config from the sequence header.
	ColorPrimaries          int
	TransferCharacteristics int
	MatrixCoefficients      int
	FullRange               bool
	ChromaSamplePosition    int

	// release returns the planes to the VideoDecoder's buffer pool (or,
	// for Decode, the still-image buffer pool).
	release func()
}

// Release tells the decoder that the caller no longer reads the frame's
// planes, so the buffer may be reused (by a VideoDecoder once no reference
// slot holds it; by a later Decode call for frames from Decode). Calling
// it more than once is harmless. Frames that are never released are
// garbage collected.
func (f *Frame) Release() {
	if f == nil || f.release == nil {
		return
	}
	r := f.release
	f.release = nil
	r()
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

// SequenceInfo is the subset of a sequence header needed before decoding
// (for example to validate an av1C box against the item data).
type SequenceInfo struct {
	Profile                 int
	StillPicture            bool
	ReducedStillPicture     bool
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
