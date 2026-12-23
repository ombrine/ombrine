// Package post implements the AV1 post-decode in-loop filters run by
// decode_frame_wrapup (AV1 specification section 7.12 ordering): the loop
// filter (7.14), CDEF (7.15), superres upscaling (7.16) and loop
// restoration (7.17). Film grain synthesis lives in package grain.
//
// The core decoder fills a Frame after all tiles of a frame have been
// decoded and calls Apply. Names follow the specification (CamelCase forms
// of the syntax elements and variables) so the code can be checked against
// it.
//
// Buffer handling: the loop filter and CDEF work in place on CurrFrame
// (CDEF keeps a two-row band buffer of unfiltered samples, so no separate
// CdefFrame is allocated). Before CDEF, the few deblocked rows that loop
// restoration reads around each 64-row stripe boundary (UpscaledCurrFrame in
// the specification) are saved. Without superres the result therefore
// aliases CurrFrame; with superres new planes of UpscaledWidth are
// allocated. Loop restoration then also runs in place on the result.
//
// All inputs are treated as untrusted: geometry and buffer sizes are
// validated up front (Apply returns an error), and per-block values that are
// out of range (block sizes, transform sizes, indices) are clamped or treated
// as "off", so no field value can cause a panic or an out-of-bounds access.
package post

import (
	"math/bits"

	. "browser/imagecodec/internal/avif/av1/spec"
	"browser/imagecodec/internal/common"
)

// SUPERRES_SCALE_MASK is (1 << 14) - 1 (spec section 3, symbols); it is an
// expression constant that the generated spec package does not carry.
const SUPERRES_SCALE_MASK = (1 << SUPERRES_SCALE_BITS) - 1

// LrUnit holds the loop restoration parameters of one restoration unit
// (LrType, LrWiener, LrSgrSet and LrSgrXqd of spec 5.11.58 read_lr_unit).
type LrUnit struct {
	// Type is LrType: RESTORE_NONE, RESTORE_WIENER or RESTORE_SGRPROJ (any
	// other value is treated as RESTORE_NONE).
	Type uint8
	// SgrSet is LrSgrSet (0..15).
	SgrSet uint8
	// Wiener is LrWiener[pass][i]: pass 0 holds the vertical filter
	// coefficients, pass 1 the horizontal ones (as read by read_lr_unit).
	Wiener [2][3]int8
	// SgrXqd is LrSgrXqd[0..1] (the final values, after the r == 0 special
	// cases of read_lr_unit).
	SgrXqd [2]int8
}

// Frame is the input of Apply. Unless noted, mode-info arrays have
// MiRows*MiCols entries indexed row*MiCols+col (row and col in units of 4x4
// luma samples).
type Frame struct {
	// Stop, if set, is polled between the filter stages (and planes);
	// when it returns true Apply returns common.ErrStopped.
	Stop func() bool
	// Threads bounds the goroutines the filters use (rows / bands of the
	// frame are filtered concurrently; the result does not depend on it).
	// 0 or 1: the calling goroutine only.
	Threads int
	// Cache, if set, keeps buffers and tables between the Apply calls of
	// one decoder (nil: allocate per call).
	Cache *Cache

	// Geometry (frame header / sequence header values).
	MiRows, MiCols int // must equal 2*((FrameHeight+7)>>3), 2*((FrameWidth+7)>>3)
	FrameWidth     int // coded (downscaled) width
	FrameHeight    int
	UpscaledWidth  int // == FrameWidth unless UseSuperres
	SubsamplingX   int // subsampling_x (0 or 1)
	SubsamplingY   int // subsampling_y (0 or 1)
	NumPlanes      int // 1 or 3
	BitDepth       int // 8, 10 or 12
	UseSuperres    bool
	SuperresDenom  int // informative only; UpscaledWidth is used

	// CurrFrame holds the reconstructed planes: sample (x, y) of plane p is
	// CurrFrame[p][y*Stride[p]+x]. Each plane must cover at least the
	// PlaneLayout size (the frame rounded up to whole 8x8 luma blocks,
	// MiCols*4 x MiRows*4 luma samples, subsampled for chroma), and all of
	// that area must hold the reconstruction exactly as the decoding process
	// produced it (CDEF and superres read the samples right of FrameWidth and
	// below FrameHeight). The loop filter and CDEF modify it in place; Apply
	// may return it as the result.
	CurrFrame [3][]uint16
	Stride    [3]int

	// MiSizes is MiSizes[row][col] (BLOCK_4X4..BLOCK_64X16).
	MiSizes []uint8
	// Skips is Skips[row][col] (0 or 1).
	Skips []uint8
	// RefFrame0 is RefFrames[row][col][0]. nil means INTRA_FRAME everywhere
	// (key frames and intra-only frames, intrabc blocks included).
	RefFrame0 []int8
	// YModes is YModes[row][col]; only consulted where RefFrame0 is an
	// inter reference (it selects loop_filter_mode_deltas). May be nil when
	// RefFrame0 is nil.
	YModes []uint8
	// SegmentIds is SegmentIds[row][col]; nil means segment 0 everywhere.
	SegmentIds []uint8
	// DeltaLFs is DeltaLFs[row][col][i] stored as DeltaLFs[i][row*MiCols+col];
	// only consulted when DeltaLfPresent (then DeltaLFs[0], and with
	// DeltaLfMulti all FRAME_LF_COUNT arrays, must be filled).
	DeltaLFs [FRAME_LF_COUNT][]int8
	// LoopfilterTxSizes is LoopfilterTxSizes[plane][row][col] of spec
	// 5.11.35 transform_block, at the resolution of 4x4 samples of the plane:
	// LoopfilterTxSizes[0] is for luma, (MiRows)*(MiCols) entries, index
	// row*MiCols+col; LoopfilterTxSizes[1] is shared by U and V (the spec
	// notes the sizes are always equal for planes 1 and 2) and has
	// (MiRows>>subsampling_y)*(MiCols>>subsampling_x) entries, index
	// (row>>subsampling_y)*(MiCols>>subsampling_x)+(col>>subsampling_x).
	// transform_block writes [ (row>>subY)+i ][ (col>>subX)+j ] for the
	// i < stepY, j < stepX 4x4 units of each transform block, where row and
	// col are the luma mode-info position of the block's top-left sample;
	// the core must drop writes that fall outside the array (transform
	// blocks may extend past MiRows/MiCols).
	LoopfilterTxSizes [2][]uint8

	// Loop filter parameters (5.9.11 loop_filter_params).
	LoopFilterLevel        [4]int // loop_filter_level[0..3]
	LoopFilterSharpness    int
	LoopFilterDeltaEnabled bool
	LoopFilterRefDeltas    [TOTAL_REFS_PER_FRAME]int
	LoopFilterModeDeltas   [2]int
	DeltaLfPresent         bool
	DeltaLfMulti           bool
	// Segmentation (5.9.14); FeatureEnabled/FeatureData are only used when
	// SegmentationEnabled.
	SegmentationEnabled bool
	FeatureEnabled      [MAX_SEGMENTS][SEG_LVL_MAX]bool
	FeatureData         [MAX_SEGMENTS][SEG_LVL_MAX]int

	// CdefEnabled is false when CDEF is off for the frame (CodedLossless,
	// allow_intrabc or !enable_cdef); then the CDEF fields are ignored.
	CdefEnabled bool
	// CdefDamping is cdef_damping_minus_3 + 3.
	CdefDamping int
	CdefBits    int
	// Strengths as stored by cdef_params, i.e. secondary strength 3 already
	// mapped to 4.
	CdefYPriStrength  [8]int
	CdefYSecStrength  [8]int
	CdefUVPriStrength [8]int
	CdefUVSecStrength [8]int
	// CdefIdx is cdef_idx per 64x64 luma block: CdefIdx[(row>>4)*CdefCols(MiCols)+(col>>4)]
	// is cdef_idx[row & ~15][col & ~15] of the specification (-1 means no
	// filtering for that 64x64 block). With 128x128 superblocks each of the
	// four 64x64 entries must be filled (read_cdef / clear_cdef already do
	// this in spec terms). Length CdefRows(MiRows)*CdefCols(MiCols).
	CdefIdx []int8

	// Loop restoration (5.9.20 lr_params and 5.11.57 read_lr).
	FrameRestorationType [3]int // RESTORE_NONE, RESTORE_WIENER, RESTORE_SGRPROJ or RESTORE_SWITCHABLE
	LoopRestorationSize  [3]int // in samples of the plane (32..256)
	// LrUnits[plane] holds unitRows*unitCols units (see LrUnitDims), index
	// unitRow*unitCols+unitCol. Only planes whose FrameRestorationType is not
	// RESTORE_NONE are consulted.
	LrUnits [3][]LrUnit
}

// CdefRows returns the number of 64x64 rows of the CdefIdx array.
func CdefRows(miRows int) int { return (miRows + 15) >> 4 }

// CdefCols returns the number of 64x64 columns of the CdefIdx array.
func CdefCols(miCols int) int { return (miCols + 15) >> 4 }

// PlaneLayout returns the minimum size, in samples of plane p, that the core
// must allocate and fill for CurrFrame[p] (Stride[p] >= w and
// len(CurrFrame[p]) >= (h-1)*Stride[p]+w). It is the area of the frame's
// mode-info grid: MiCols*4 x MiRows*4 luma samples, shifted by the chroma
// subsampling for p > 0. No margin outside this area is needed.
func PlaneLayout(miRows, miCols, subX, subY, p int) (w, h int) {
	if p == 0 {
		subX, subY = 0, 0
	}
	return (miCols * MI_SIZE) >> subX, (miRows * MI_SIZE) >> subY
}

// CountUnitsInFrame is count_units_in_frame of spec 5.11.57.
func CountUnitsInFrame(unitSize, frameSize int) int {
	if unitSize <= 0 {
		return 1
	}
	return max((frameSize+(unitSize>>1))/unitSize, 1)
}

// LrUnitDims returns unitRows and unitCols of the loop restoration units of
// a plane with the given subsampling (0, 0 for luma), as computed by read_lr:
// count_units_in_frame(unitSize, Round2(FrameHeight, subY)) and
// count_units_in_frame(unitSize, Round2(UpscaledWidth, subX)).
func LrUnitDims(unitSize, frameHeight, upscaledWidth, subX, subY int) (unitRows, unitCols int) {
	return CountUnitsInFrame(unitSize, round2(frameHeight, subY)),
		CountUnitsInFrame(unitSize, round2(upscaledWidth, subX))
}

func round2(x, n int) int {
	if n == 0 {
		return x
	}
	return (x + (1 << (n - 1))) >> n
}

func clip3(lo, hi, x int) int {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// floorLog2 is FloorLog2 for x > 0 (-1 for x == 0).
func floorLog2(x int) int {
	return bits.Len(uint(x)) - 1
}

// Limits on the geometry Apply accepts; the core enforces the real image
// limits before allocating, these only bound work for inconsistent input.
const (
	maxDim = 1 << 16
)

func errf(format string, args ...any) error {
	return common.Errorf(common.ErrFormat, "av1 post: "+format, args...)
}

// planeSub returns the subsampling of plane p.
func (f *Frame) planeSub(p int) (int, int) {
	if p == 0 {
		return 0, 0
	}
	return f.SubsamplingX, f.SubsamplingY
}

// usesLr reports whether any plane uses loop restoration (UsesLr).
func (f *Frame) usesLr() bool {
	for p := 0; p < f.NumPlanes; p++ {
		if f.FrameRestorationType[p] != RESTORE_NONE {
			return true
		}
	}
	return false
}

func (f *Frame) validate() error {
	if f == nil {
		return errf("nil frame")
	}
	if f.BitDepth != 8 && f.BitDepth != 10 && f.BitDepth != 12 {
		return errf("bad bit depth %d", f.BitDepth)
	}
	if f.NumPlanes != 1 && f.NumPlanes != 3 {
		return errf("bad plane count %d", f.NumPlanes)
	}
	if f.SubsamplingX&^1 != 0 || f.SubsamplingY&^1 != 0 || (f.SubsamplingY == 1 && f.SubsamplingX == 0) {
		return errf("bad subsampling %d,%d", f.SubsamplingX, f.SubsamplingY)
	}
	if f.FrameWidth < 1 || f.FrameHeight < 1 || f.FrameWidth > maxDim || f.FrameHeight > maxDim {
		return errf("bad frame size %dx%d", f.FrameWidth, f.FrameHeight)
	}
	if f.MiCols != 2*((f.FrameWidth+7)>>3) || f.MiRows != 2*((f.FrameHeight+7)>>3) {
		return errf("mode info grid %dx%d does not match frame size", f.MiCols, f.MiRows)
	}
	if f.UseSuperres {
		// FrameWidth = (UpscaledWidth*8 + denom/2) / denom with denom 9..16.
		if f.UpscaledWidth < f.FrameWidth || f.UpscaledWidth > 2*f.FrameWidth+16 || f.UpscaledWidth > maxDim {
			return errf("bad upscaled width %d for width %d", f.UpscaledWidth, f.FrameWidth)
		}
	} else if f.UpscaledWidth != f.FrameWidth {
		return errf("upscaled width %d without superres", f.UpscaledWidth)
	}
	n := f.MiRows * f.MiCols
	for p := 0; p < f.NumPlanes; p++ {
		subX, subY := f.planeSub(p)
		w, h := PlaneLayout(f.MiRows, f.MiCols, subX, subY, p)
		if f.Stride[p] < w || len(f.CurrFrame[p]) < (h-1)*f.Stride[p]+w {
			return errf("plane %d buffer too small", p)
		}
	}
	if len(f.MiSizes) < n || len(f.Skips) < n {
		return errf("mode info arrays too small")
	}
	if f.RefFrame0 != nil && (len(f.RefFrame0) < n || len(f.YModes) < n) {
		return errf("reference frame arrays too small")
	}
	if f.SegmentIds != nil && len(f.SegmentIds) < n {
		return errf("segment id array too small")
	}
	if f.LoopFilterLevel[0] != 0 || f.LoopFilterLevel[1] != 0 {
		if len(f.LoopfilterTxSizes[0]) < n {
			return errf("luma transform size array too small")
		}
		if f.NumPlanes > 1 && len(f.LoopfilterTxSizes[1]) < (f.MiRows>>f.SubsamplingY)*(f.MiCols>>f.SubsamplingX) {
			return errf("chroma transform size array too small")
		}
		if f.DeltaLfPresent {
			k := 1
			if f.DeltaLfMulti {
				k = FRAME_LF_COUNT
			}
			for i := 0; i < k; i++ {
				if len(f.DeltaLFs[i]) < n {
					return errf("delta lf array too small")
				}
			}
		}
	}
	if f.CdefEnabled {
		if f.CdefBits < 0 || f.CdefBits > 3 {
			return errf("bad cdef_bits %d", f.CdefBits)
		}
		if len(f.CdefIdx) < CdefRows(f.MiRows)*CdefCols(f.MiCols) {
			return errf("cdef_idx array too small")
		}
	}
	for p := 0; p < f.NumPlanes; p++ {
		switch f.FrameRestorationType[p] {
		case RESTORE_NONE:
			continue
		case RESTORE_WIENER, RESTORE_SGRPROJ, RESTORE_SWITCHABLE:
		default:
			return errf("bad restoration type %d", f.FrameRestorationType[p])
		}
		us := f.LoopRestorationSize[p]
		if us != 32 && us != 64 && us != 128 && us != 256 {
			return errf("bad restoration unit size %d", us)
		}
		subX, subY := f.planeSub(p)
		ur, uc := LrUnitDims(us, f.FrameHeight, f.UpscaledWidth, subX, subY)
		if len(f.LrUnits[p]) < ur*uc {
			return errf("restoration unit array too small")
		}
	}
	return nil
}

// Apply runs loop filter, CDEF, superres upscaling and loop restoration on f
// and returns the final planes (UpscaledWidth x FrameHeight luma, plane p
// sample (x, y) at planes[p][y*strides[p]+x]), which may alias f's buffers
// (CurrFrame is modified in place in any case). It does not panic for any
// field values a corrupt stream could produce: sizes are validated up front
// (an error is returned) and invalid per-block values are treated as "off".
func Apply(f *Frame) (planes [3][]uint16, strides [3]int, err error) {
	if err = f.validate(); err != nil {
		return planes, strides, err
	}
	stopped := func() bool { return f.Stop != nil && f.Stop() }
	if f.LoopFilterLevel[0] != 0 || f.LoopFilterLevel[1] != 0 {
		loopFilterFrame(f)
	}
	if stopped() {
		return [3][]uint16{}, [3]int{}, common.ErrStopped
	}
	var lines [3]*lrLines
	lr := f.usesLr()
	if lr {
		for p := 0; p < f.NumPlanes; p++ {
			if f.FrameRestorationType[p] != RESTORE_NONE {
				lines[p] = saveLrLines(f, p)
			}
		}
	}
	if f.CdefEnabled {
		cdefFrame(f)
	}
	if stopped() {
		return [3][]uint16{}, [3]int{}, common.ErrStopped
	}
	for p := 0; p < f.NumPlanes; p++ {
		planes[p], strides[p] = f.CurrFrame[p], f.Stride[p]
	}
	if f.UseSuperres {
		for p := 0; p < f.NumPlanes; p++ {
			if stopped() {
				return [3][]uint16{}, [3]int{}, common.ErrStopped
			}
			planes[p], strides[p] = upscalePlane(f, p)
			if lines[p] != nil {
				lines[p].upscale(f, p)
			}
		}
	}
	if lr {
		for p := 0; p < f.NumPlanes; p++ {
			if stopped() {
				return [3][]uint16{}, [3]int{}, common.ErrStopped
			}
			if lines[p] != nil {
				restorePlane(f, p, planes[p], strides[p], lines[p])
			}
		}
	}
	return planes, strides, nil
}
